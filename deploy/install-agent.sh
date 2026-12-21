#!/usr/bin/env bash
# compute-sentinel agent 一键安装脚本（Debian/Ubuntu，需 root）
# 用法：sudo bash install-agent.sh
set -euo pipefail

RED='\033[0;31m'; GRN='\033[0;32m'; YLW='\033[1;33m'; NC='\033[0m'
info()  { echo -e "${GRN}[+]${NC} $*"; }
warn()  { echo -e "${YLW}[!]${NC} $*"; }
err()   { echo -e "${RED}[x]${NC} $*" >&2; }
die()   { err "$*"; exit 1; }

[[ $EUID -eq 0 ]] || die "请用 root 运行：sudo bash install-agent.sh"

for cmd in curl systemctl; do
  command -v "$cmd" >/dev/null 2>&1 || die "缺少命令：$cmd"
done

ARCH=$(uname -m)
case "$ARCH" in
  x86_64)  GOARCH=amd64 ;;
  aarch64) GOARCH=arm64 ;;
  armv7l)  GOARCH=arm ;;
  *) die "不支持的架构：$ARCH" ;;
esac

INSTALL_DIR=/usr/local/bin
CONFIG_DIR=/etc/cs-agent
CONFIG_FILE=$CONFIG_DIR/config.yaml
SERVICE_FILE=/etc/systemd/system/cs-agent.service

echo "=== compute-sentinel agent 安装 ==="
echo

read -rp "中心服务端地址（如 http://192.168.1.100:18080）: " SERVER_URL
SERVER_URL=${SERVER_URL%/}
[[ "$SERVER_URL" =~ ^https?:// ]] || die "地址必须以 http:// 或 https:// 开头"

read -rp "管理员用户名: " ADMIN_USER
read -rsp "管理员密码: " ADMIN_PASS; echo

read -rp "本机标识 agent_id（回车用主机名 $(hostname -s)）: " AGENT_ID
AGENT_ID=${AGENT_ID:-$(hostname -s)}
[[ -n "$AGENT_ID" ]] || die "agent_id 不能为空"

read -rp "上报间隔（回车默认 10s）: " INTERVAL
INTERVAL=${INTERVAL:-10s}

info "测试服务端连通性…"
curl -sf -o /dev/null --max-time 10 "$SERVER_URL/" || die "无法访问 $SERVER_URL"

info "登录管理端…"
LOGIN_BODY="{\"username\":\"$ADMIN_USER\",\"password\":\"$ADMIN_PASS\"}"
LOGIN_RESP=$(curl -s --max-time 10 -c - -X POST "$SERVER_URL/api/v1/auth/login" \
  -H 'Content-Type: application/json' \
  -d "$LOGIN_BODY") || die "登录请求失败"
if ! echo "$LOGIN_RESP" | grep -q '"id"'; then
  die "登录失败：$LOGIN_RESP"
fi
SESSION=$(echo "$LOGIN_RESP" | awk '$6=="cs_session"{print $7}' | tail -1)
[[ -n "$SESSION" ]] || die "未获取到会话 cookie"
info "登录成功"

info "签发 agent token…"
TOKEN_BODY="{\"name\":\"$AGENT_ID\"}"
TOKEN_RESP=$(curl -s --max-time 10 -X POST "$SERVER_URL/api/v1/admin/agent-tokens" \
  -H 'Content-Type: application/json' \
  -b "cs_session=$SESSION" \
  -d "$TOKEN_BODY") || die "token 签发请求失败"
TOKEN=$(echo "$TOKEN_RESP" | grep -o '"token":"[^"]*"' | cut -d'"' -f4)
[[ -n "$TOKEN" ]] || die "token 签发失败：$TOKEN_RESP"
TOKEN_SHORT=$(echo "$TOKEN" | cut -c1-12)
info "token 签发成功：${TOKEN_SHORT}…"

install -d "$INSTALL_DIR" "$CONFIG_DIR"

if command -v go >/dev/null 2>&1; then
  info "检测到 Go，从源码构建 agent…"
  BUILD_DIR=$(mktemp -d)
  trap 'rm -rf "$BUILD_DIR"' EXIT
  git clone --depth 1 https://github.com/hotyue/compute-sentinel.git "$BUILD_DIR/cs" >/dev/null 2>&1 \
    || die "克隆仓库失败"
  (cd "$BUILD_DIR/cs" && GOOS=linux GOARCH=$GOARCH CGO_ENABLED=0 go build -trimpath -o "$INSTALL_DIR/cs-agent" ./cmd/agent) \
    || die "构建失败"
  info "构建完成：$INSTALL_DIR/cs-agent"
else
  if [[ -f "$INSTALL_DIR/cs-agent" ]]; then
    warn "$INSTALL_DIR/cs-agent 已存在，跳过"
  else
    die "目标机没有 Go，且暂无预编译二进制。请先交叉编译后 scp 到 $INSTALL_DIR/cs-agent"
  fi
fi

chmod +x "$INSTALL_DIR/cs-agent"

cat > "$CONFIG_FILE" <<EOF
agent_id: $AGENT_ID
interval: $INTERVAL
targets:
  - url: $SERVER_URL
    token: ***
collectors:
  system: true
  gpu: auto
EOF
info "配置已写入：$CONFIG_FILE"

cat > "$SERVICE_FILE" <<EOF
[Unit]
Description=compute-sentinel agent ($AGENT_ID)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$INSTALL_DIR/cs-agent -config $CONFIG_FILE
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
info "systemd 服务已写入"

systemctl daemon-reload
systemctl enable --now cs-agent >/dev/null 2>&1
sleep 2
if systemctl is-active --quiet cs-agent; then
  info "服务已启动"
else
  err "服务启动失败，查看：journalctl -u cs-agent -n 20"
  exit 1
fi

info "等待首个上报周期…"
sleep $(( ${INTERVAL%s} + 2 ))
SERVERS=$(curl -s --max-time 10 -b "cs_session=$SESSION" "$SERVER_URL/api/v1/servers")
if echo "$SERVERS" | grep -q "$AGENT_ID"; then
  info "服务端已看到 $AGENT_ID，安装完成 ✅"
else
  warn "服务端暂未看到 $AGENT_ID，稍后刷新 Web 确认"
fi

echo
echo "=== 安装完成 ==="
echo "  二进制：$INSTALL_DIR/cs-agent"
echo "  配置：  $CONFIG_FILE"
echo "  服务：  systemctl status cs-agent"
echo "  日志：  journalctl -u cs-agent -f"