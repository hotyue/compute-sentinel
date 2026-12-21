# Debian 算力机部署 agent 教程

在另一台 Debian 机器上部署 compute-sentinel 客户端（agent），把指标上报到中心平台。

- agent 是 Go 单二进制，零运行时依赖，只需 `curl` + NVIDIA 驱动（有 N 卡才需要）
- 服务端地址：`http://<中心服务器IP>:18080`（当前部署在 emby 上）

---

## 0. 一键安装（推荐）

**前置**：先在管理端创建 agent token——Web 管理界面 → 系统管理 → Agent Token → 新建，复制生成的 token（`csat_` 开头）。

Debian/Ubuntu 机器上直接执行（需 root，自动装依赖、自动配 systemd）：

```bash
sudo bash <(curl -s https://raw.githubusercontent.com/hotyue/compute-sentinel/master/deploy/install-agent.sh)
```

按提示输入服务端地址、token、agent_id、上报间隔即可。
安装完成后可直接跳到本文第 6 节验证上线。下面是手动安装步骤（一键脚本不适用时参考）。

---

## 1. 在管理端签发 agent token

登录 Web 管理界面（`http://<中心服务器IP>:18080`）→ 系统管理 → Agent Token → 新建，
给新机器起个名字（如 `gpu-node-02`），复制生成的 token。

> token 只显示一次，丢了只能吊销重签。

也可以用 API 签发（需要管理员会话 cookie）：

```bash
curl -s -X POST http://<中心服务器IP>:18080/api/v1/admin/agent-tokens \
  -H 'Content-Type: application/json' \
  -b 'session=<你的登录cookie>' \
  -d '{"name":"gpu-node-02"}'
```

## 2. 下载并安装 agent 二进制

在 Debian 机器上执行（x86_64）：

```bash
# 从本机仓库构建（推荐，保证和最新代码一致）
cd /path/to/compute-sentinel
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o bin/cs-agent ./cmd/agent

# 或者直接从 GitHub Actions 的构建产物拿（见 CI 配置）
# 然后 scp 到目标机：
scp bin/cs-agent user@<新机器IP>:/usr/local/bin/cs-agent
ssh user@<新机器IP> 'chmod +x /usr/local/bin/cs-agent'
```

> 如果目标机不能从本仓库拷贝，也可以在目标机上装 Go 后直接 `go build`，
> 或告诉我，我编好传给你。

## 3. 配置 config.yaml

在目标机上创建 `/etc/cs-agent/config.yaml`：

```yaml
agent_id: gpu-node-02        # 唯一标识，会出现在指标的 server 标签里，别和现有机器重复
interval: 10s                # 上报周期
targets:
  - url: http://<中心服务器IP>:18080
    token: <第1步签发的token>
collectors:
  system: true               # CPU/内存/磁盘/网络
  gpu: auto                  # 自动探测 NVIDIA；没 N 卡会自动跳过
labels:
  site: 机房B                # 可选：自定义标签
```

```bash
sudo mkdir -p /etc/cs-agent
sudo chown $USER /etc/cs-agent   # 或按实际用户调整
```

## 4. 前台试跑一轮（验证）

```bash
/usr/local/bin/cs-agent -config /etc/cs-agent/config.yaml -once
```

看到采集输出、无报错即正常。`-once` 只采一轮就退出，适合调试。

## 5. 配置 systemd 常驻

创建 `/etc/systemd/system/cs-agent.service`：

```ini
[Unit]
Description=compute-sentinel agent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/cs-agent -config /etc/cs-agent/config.yaml
Restart=always
RestartSec=5
# 可选：以非 root 运行（采集系统指标不需要 root）
# User=csagent

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now cs-agent
sudo systemctl status cs-agent     # 确认 active (running)
```

## 6. 验证上线

回到管理端 Web 界面 → 服务器总览，等 1~2 个采集周期，新机器应出现在列表里，
CPU/内存/GPU 指标开始出图。

也可以直接查 API：

```bash
curl -s -b 'session=<cookie>' http://<中心服务器IP>:18080/api/v1/servers | python3 -m json.tool
```

## 常见问题

| 现象 | 原因/处理 |
| --- | --- |
| agent 启动报 `config: targets[0].token required` | config.yaml 里 token 没填或缩进错了 |
| `config: parse config ... did not find expected alphabetic or numeric character` | config.yaml 的 url/token 行混入异常字符（如终端插件把 URL 包成 `` @url:`...` ``）；`cat /etc/cs-agent/config.yaml` 检查并改成纯地址 |
| journalctl 日志行尾被截断（`>`） | 用 `journalctl -u cs-agent -o cat -l` 查看完整日志 |
| 服务反复重启（status=1/FAILURE） | 前台跑 `/usr/local/bin/cs-agent -config /etc/cs-agent/config.yaml` 看完整报错 |
| 管理端看不到新机器 | 检查 `agent_id` 是否和现有机器重复；检查 token 是否被吊销；`journalctl -u cs-agent` 看上报是否报错 |
| GPU 指标缺失 | 目标机需要有 NVIDIA 驱动且 `nvidia-smi` 可用；`gpu: auto` 探测不到会跳过 GPU 采集 |
| 上报失败但 agent 不退出 | 正常，agent 会本地缓存重发，网络恢复后自动补传 |