#!/usr/bin/env bash
# compute-sentinel agent 一键安装脚本（Debian/Ubuntu，需 root）
# 用法：sudo bash install-agent.sh
# 自动检测并安装缺失依赖（curl、git、go）
# 注意：token 需提前在管理端手动创建（Web 管理界面 → 系统管理 → Agent Token → 新建）
set -euo pipefail

RED='\033[0;31m'; GRN='\033[0;32m'; YLW='\033[1;33m'; NC='\033[0m'
info()  { echo -e "${GRN}[+]${NC} $*"; }
warn()  { echo -e "${YLW}[!]${NC} $*"; }
err()   { echo -e "${RED}[x]${NC} $*" >&2; }
die()   { err "$*"; exit 1; }

[[ $EUID -eq 0 ]] || die "请用 root 运行：sudo bash install-agent.sh"

# ---------- 0. 依赖检测与安装 ----------
install_deps() {
  local missing=()
  command -v curl >/dev/null 2>&1 || missing+=(curl)
  command -v git >/dev/null 2>&1 || missing+=(git)
  command -v go >/dev/null 2>&1 || missing+=(golang)

  if [[ ${#missing[@]} -gt 0 ]]; then
    info "检测到缺失依赖：${missing[*]}，正在安装…"
    apt-get update -qq
    for pkg in "${missing[@]}"; do
      info "安装 $pkg…"
      apt-get install -y -qq "$pkg" >/dev/null 2>&1 || die "安装 $pkg 失败"
    done
    info "依赖安装完成"
  else
    info "所有依赖已就绪"
  fi
}

install_deps

# 验证关键命令
for cmd in curl git go systemctl; do
  command -v "$cmd" >/dev/null 2>&1 || die "缺少命令：$cmd（请手动安装）"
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

echo
echo "=== compute-sentinel agent 安装 ==="
echo "提示：token 请提前在管理端创建（Web → 系统管理 → Agent Token → 新建）"
echo

# ---------- 1. 交互输入 ----------
read -rp "中心服务端地址（如 http://192.168.1.100:18080）: " SERVER_URL
# 清理可能的 @url: 前缀（某些终端/浏览器插件会自动添加）
if [[ "$SERVER_URL" =~ ^@url:\`(.*)\`$ ]]; then
  SERVER_URL="${BASH_REMATCH[1]}"
elif [[ "$SERVER_URL" =~ ^@url:(.*)$ ]]; then
  SERVER_URL="${BASH_REMATCH[1]}"
fi
SERVER_URL=${SERVER_URL%/}
[[ "$SERVER_URL" =~ ^https?:// ]] || die "地址必须以 http:// 或 https:// 开头"
info "服务端地址：$SERVER_URL"

read -rp "Agent Token（csat_ 开头，管理端提前创建）: " TOKEN
# 清理可能的 @url: 前缀
if [[ "$TOKEN" =~ ^@url:\`(.*)\`$ ]]; then
  TOKEN="${BASH_REMATCH[1]}"
elif [[ "$TOKEN" =~ ^@url:(.*)$ ]]; then
  TOKEN="${BASH_REMATCH[1]}"
fi
[[ "$TOKEN" =~ ^csat_ ]] || die "token 格式错误（应为 csat_ 开头）：$TOKEN"
info "token 已输入：$(echo "$TOKEN" | cut -c1-12)…"

read -rp "本机标识 agent_id（回车用主机名 $(hostname -s)）: " AGENT_ID
AGENT_ID=${AGENT_ID:-$(hostname -s)}
[[ -n "$AGENT_ID" ]] || die "agent_id 不能为空"

read -rp "上报间隔（回车默认 10s）: " INTERVAL
INTERVAL=${INTERVAL:-10s}

# ---------- 2. 连通性验证 ----------
info "测试服务端连通性…"
curl -sf -o /dev/null --max-time 10 "$SERVER_URL/" || die "无法访问 $SERVER_URL，请检查地址/网络/防火墙"

# ---------- 3. 构建二进制 ----------
install -d "$INSTALL_DIR" "$CONFIG_DIR"

info "从 GitHub 克隆仓库并构建 agent…"
BUILD_DIR=$(mktemp -d)
trap 'rm -rf "$BUILD_DIR"' EXIT

git clone --depth 1 https://github.com/hotyue/compute-sentinel.git "$BUILD_DIR/cs" >/dev/null 2>&1 \
  || die "克隆仓库失败，请检查网络"

(cd "$BUILD_DIR/cs" && GOOS=linux GOARCH=$GOARCH CGO_ENABLED=0 go build -trimpath -o "$INSTALL_DIR/cs-agent" ./cmd/agent) \
  || die "构建失败"

info "构建完成：$INSTALL_DIR/cs-agent"
chmod +x "$INSTALL_DIR/cs-agent"

# ---------- 4. 写配置 ----------
cat > "$CONFIG_FILE" <<EOF
agent_id: $AGENT_ID
interval: $INTERVAL
targets:
  - url: $SERVER_URL
    token: "$TOKEN"
collectors:
  system: true
  gpu: auto
EOF
grep -qF -- "$TOKEN" "$CONFIG_FILE" || die "配置写入异常：token 未落入 $CONFIG_FILE"
info "配置已写入：$CONFIG_FILE"

# ---------- 5. systemd ----------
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
info "systemd 服务已写入：$SERVICE_FILE"

systemctl daemon-reload
systemctl enable --now cs-agent >/dev/null 2>&1
sleep 2
if systemctl is-active --quiet cs-agent; then
  info "服务已启动：cs-agent（active）"
else
  err "服务启动失败，查看日志：journalctl -u cs-agent -o cat -l -n 20"
  exit 1
fi

# ---------- 6. 验证 ----------
info "等待首个上报周期（${INTERVAL}）…"
sleep $(( ${INTERVAL%s} + 2 ))
if journalctl -u cs-agent --no-pager -n 30 -o cat 2>/dev/null | grep -q "reported:"; then
  info "agent 已成功上报，安装完成 ✅"
elif journalctl -u cs-agent --no-pager -n 30 -o cat 2>/dev/null | grep -q "push failed"; then
  die "上报被服务端拒绝（多为 token 无效或地址不可达），查看：journalctl -u cs-agent -n 20 --no-pager"
else
  warn "暂未确认上报成功，稍后用 journalctl -u cs-agent -f 或管理端 Web 查看"
fi

echo
echo "=== 安装完成 ==="
echo "  二进制：$INSTALL_DIR/cs-agent"
echo "  配置：  $CONFIG_FILE"
echo "  服务：  systemctl status cs-agent"
echo "  日志：  journalctl -u cs-agent -f"