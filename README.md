# compute-sentinel 算力服务器集中监控平台

B/S 架构的算力服务器集中监控：各服务器装轻量 agent 采集 CPU/GPU/温度/功耗等指标上报中心平台，平台提供 Web 监控 + 开放 API。Go 单二进制，agent 零运行时依赖。

> 状态：**v0.0.1**。核心链路已端到端跑通并能日常使用：agent 采集（系统 + NVIDIA GPU）→ 服务端 ingest → VictoriaMetrics 存储 → 鉴权 + 查询 API → 告警引擎（TG/HA/Bark 通道）→ 每日日报（Telegram ASCII 图表）。Web UI（Vue3 + ECharts：监控总览 / 告警 / 日报 / 系统管理：规则、通道、Token、用户）与 GitHub Actions CI 已完成；另附 **Windows 桌面悬浮插件**（半透明卡片，见下节）。

## 架构

```
算力服务器 × N                     监控平台
┌────────────────────┐    token   ┌─────────────────────────────┐
│ cs-agent           │──POST────▶│ cs-server                   │
│  系统采集(gopsutil) │  ingest    │  /api/v1/ingest  鉴权+校验   │
│  GPU采集(nvidia-smi │           │  /api/v1/auth      管理员会话 │
│  本地缓存+重试)     │           │  /api/v1/admin     token管理  │
└────────────────────┘           │  /api/v1/servers   指标查询   │
                                 └──────────┬──────────────────┘
                                            ▼
                                 ┌─────────────────────┐
                                 │ VictoriaMetrics     │
                                 │ 时序存储 + PromQL    │
                                 └─────────────────────┘
```

- **agent**：单二进制 + 一个 config.yaml；系统指标（CPU/内存/磁盘/网络）+ GPU 适配器（NVIDIA 已实现，AMD/国产卡按同一框架扩展）；推送失败本地缓存重发。
- **server**：单二进制；管理员会话 + agent token 双轨鉴权；指标转 JSON line 写入 VictoriaMetrics；查询 API 按指标名拼 PromQL 代理 VM。
- **存储**：VictoriaMetrics（单二进制或 docker），存储层留接口可替换。

## 快速开始（开发机）

```bash
# 构建
go build -o bin/cs-server.exe ./cmd/server
go build -o bin/cs-agent.exe  ./cmd/agent

# 1. 起 VictoriaMetrics（任意方式，监听 127.0.0.1:8428）
# 2. 起服务端（首次启动自动创建 admin，密码取 CS_ADMIN_PASSWORD，未设置则随机生成并打印到日志）
CS_LISTEN=127.0.0.1:18080 \
CS_VM_URL=http://127.0.0.1:8428 \
CS_DATA_DIR=./data \
CS_WEB_DIR=./web \
CS_ADMIN_PASSWORD=change-me-in-production \
./bin/cs-server.exe

# 3. 登录 Web API 签发 agent token，配到 agent 的 config.yaml，运行：
./bin/cs-agent.exe -config config.yaml        # 常驻，按 interval 上报
./bin/cs-agent.exe -config config.yaml -once  # 只采一轮，调试用
./bin/cs-agent.exe -config config.yaml -debug # 只打印采集结果，不上报
```

### agent 配置示例（config.yaml）

```yaml
agent_id: gpu-node-07        # 唯一标识，出现在指标的 server 标签里
interval: 10s
targets:
  - url: http://monitor.example.com:18080
    token: YOUR_AGENT_TOKEN   # 管理端签发，可吊销
collectors:
  system: true
  gpu: auto                  # auto=自动探测；或显式 [nvidia, amd, ...]
labels:
  site: 机房A
  role: training
```

## 服务端环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `CS_LISTEN` | `:8080` | 监听地址 |
| `CS_VM_URL` | `http://127.0.0.1:8428` | VictoriaMetrics 地址 |
| `CS_DATA_DIR` | `./data` | SQLite 数据目录（用户/token/规则） |
| `CS_WEB_DIR` | `./web/dist` | 前端静态文件目录 |
| `CS_ADMIN_USER` / `CS_ADMIN_PASSWORD` | `admin` / 随机 | 首次启动引导管理员；密码未设置时生成并打印到日志 |
| `CS_ALERT_INTERVAL` | `30s` | 告警规则评估周期 |
| `CS_REPORT_INTERVAL` | `30s` | 日报调度检查周期（到发送时刻才真正发送） |

## API 一览（/api/v1）

| 端点 | 鉴权 | 说明 |
| --- | --- | --- |
| `POST /ingest` | agent token | 指标上报（JSON，多目标） |
| `POST /auth/login` `GET /auth/me` `POST /auth/logout` | — / 会话 | 管理员登录 |
| `GET/POST /admin/agent-tokens` `DELETE /admin/agent-tokens/{id}` | operator+ | agent token 签发/吊销 |
| `GET/POST /admin/users` `DELETE /admin/users/{name}` | 管理员 | 用户管理 |
| `GET /servers` | 会话 | 在线服务器列表 |
| `GET /servers/{id}/query_range?metric=&start=&end=&step=` | 会话 | 指标区间查询（代理 VM PromQL） |
| `GET /alert-rules` `GET /alert-events` | 会话 | 告警规则 / 事件列表 |
| `POST/PUT/DELETE /admin/alert-rules[/{id}]` | operator | 规则管理（PromQL 比较表达式 + for 持续时间 + 级别） |
| `POST/PUT/DELETE /admin/alert-channels[/{id}]` | operator | 通道管理（telegram / bark / homeassistant） |
| `POST /admin/alert-channels/{id}/test` | operator | 发送测试消息验证通道 |
| `GET /reports` | 会话 | 日报配置列表 + 已知节点 |
| `PUT/DELETE /admin/reports/{server}` | operator | 节点日报配置（开关/发送时刻/运算阈值） |
| `POST /admin/reports/{server}/test` | operator | 立即生成并发送"昨天"的日报（测试） |
| `GET /healthz` | — | 健康检查（探测 VM 连通性） |

## 告警

规则 = PromQL 比较表达式 + `for` 持续时间 + 级别；服务端按 `CS_ALERT_INTERVAL` 周期对 VictoriaMetrics 做即时查询，违规持续 ≥ for 触发（firing），恢复发 resolved 通知，firing 期间可按 `repeat_sec` 重复提醒。事件入库（保留最近 2000 条）。

```bash
# 通道（凭据只存 SQLite，列表接口脱敏返回）
curl -X POST .../api/v1/admin/alert-channels -d '{
  "name": "tg", "type": "telegram",
  "config": {"bot_token": "***", "chat_id": "123"}}'
# bark：{"server_url"(可选,默认 https://api.day.app), "key", "group"(可选), "sound"(可选)}
# homeassistant：{"url": "http://ha:8123", "webhook_id": "cs_alert"}（HA 侧建 webhook trigger 自动化）

# 规则：GPU 温度高于 85°C 持续 2 分钟触发，每 30 分钟重复提醒
curl -X POST .../api/v1/admin/alert-rules -d '{
  "name": "gpu-temp", "expr": "cs_gpu_temp_c > 85",
  "for_sec": 120, "severity": "critical", "repeat_sec": 1800}'
```

可用指标（`cs_` 前缀）：`cpu_util_pct`、`cpu_load1`、`cpu_temp_c`、`uptime_sec`、`mem_used_bytes`/`mem_total_bytes`、`swap_used_bytes`、`disk_used_pct`、`net_rx_bytes_total`/`net_tx_bytes_total`、`gpu_util_pct`、`gpu_temp_c`、`gpu_mem_used_bytes`/`gpu_mem_total_bytes`、`gpu_power_w`/`gpu_power_limit_w`、`gpu_clock_mhz`、`gpu_ecc_errors`、`gpu_throttle_mask`（降频原因位掩码，驱动 465+，不支持时不产生序列）（均带 server 等标签）。

## 日报

每个算力节点可单独开启每日日报：服务端在设定时刻（北京时间）把该节点**昨天完整 24 小时**的 GPU 有效利用率聚合为逐小时 ASCII 柱状图，经 Telegram 通道发送（复用告警通道体系）。

- **口径**：利用率 = `cs_gpu_util_pct`（GPU 利用率，非功率）；多卡聚合为节点级（同时刻各卡均值）。
- **运算** = util ≥ 阈值（默认 20%，可按节点配置）的采样；**受限** = 运算采样中命中降频原因位（功耗墙/硬件 slow down/温度墙/power brake；idle、应用时钟、sync boost 属正常状态不计）。
- **有效利用率**（每小时）= 运算分钟/60 × 运算时平均 util；全天值按采样数加权。
- 每节点每天至多发送一次；昨天无数据（节点离线）则跳过不发空报。
- 配置入口：Web「日报」页；发送需要已配置启用的 Telegram 通道（管理 → 通道）。

```bash
# 给节点 t480-dev 开日报，每天北京时间 08:30 发送，运算阈值 25%
curl -X PUT .../api/v1/admin/reports/t480-dev \
  -d '{"enabled": true, "send_time": "08:30", "util_threshold": 25}'
# 立即测试发送（生成昨天的日报）
curl -X POST .../api/v1/admin/reports/t480-dev/test
```

## Windows 桌面悬浮插件

单文件桌面挂件（`cmd/widget`，纯 Win32 + GDI 绘制，约 7 MB，无运行库依赖；Win10 1703+ / Win11 x64）：贴在桌面层的半透明圆角卡片，实时显示**单个算力节点**的状态。

![Windows 桌面悬浮插件](docs/widget.png)

**下载**：本仓库 [Releases](https://github.com/hotyue/compute-sentinel/releases) 页附件 `compute-sentinel-widget-windows-amd64.exe`（v0.0.1 起提供）。

**安装**

1. 把 exe 放到固定目录（如 `C:\Tools\ComputeSentinel\`），双击运行。
2. 首次运行会弹出登录框：填服务器地址（如 `http://<中心IP>:18080`）、用户名、密码（Web 管理台账号）。
3. 登录成功后卡片出现在主屏工作区右上角；左键拖到喜欢的位置即可，位置会记住。
4. 开机自启：`Win+R` → 输入 `shell:startup` → 把 exe 的快捷方式（右键 exe → 创建快捷方式）放进该文件夹。

**显示**

- 头部：状态点（绿 = 在线 / 红 = 离线）+ 节点名 + ▾。
- GPU：利用率大数字（按负载变色）+ 温度（<70 绿 / ≥70 橙 / ≥85 红）+ 近 1 小时利用率迷你曲线（纵轴自适应、面积填充）。
- 四列指标：**功耗** W（进度条 = 占功耗上限比例，取 `cs_gpu_power_w` / `cs_gpu_power_limit_w`）、**显存** 已用/总量（按 GiB 换算，与 nvidia-smi 一致）、**CPU** %、**内存** %（进度条 ≥75% 橙、≥90% 红）。
- 页脚：`更新 HH:MM:SS`，每 10 秒刷新；节点超过 2 分钟无数据判离线，显示 `离线 · 最后数据 x 分钟前`；请求失败显示 `拉取失败`。
- 外观：整卡不透明度 190/255（约 75%），圆角 14 逻辑像素，尺寸按屏幕 DPI 自适应；窗口为分层窗口（每帧 GDI 画到内存位图再贴屏）。

**交互**

- 左键拖动移动卡片；位置写入配置。
- 右键菜单：节点列表（● 为当前节点，点击切换）/ 刷新 / 重新登录… / 退出。

**凭据与配置**

- 配置：`%APPDATA%\ComputeSentinelWidget\config.json`（服务器地址、用户名、密码密文、位置、上次选中节点）。
- 密码用 Windows DPAPI 加密（`CryptProtectData`）后存盘，绑定当前 Windows 用户——配置文件不能直接拷到别的机器/账户使用，每台机器各自登录一次即可。

**数据来源**：`POST /api/v1/auth/login` → `GET /api/v1/servers` → 并发请求 `GET /api/v1/servers/{id}/query_range`（最近 1 小时，`step=60s`）拉 `cs_gpu_util_pct`、`cs_gpu_temp_c`、`cs_gpu_mem_used_bytes`/`cs_gpu_mem_total_bytes`、`cs_gpu_power_w`/`cs_gpu_power_limit_w`、`cs_cpu_util_pct`、`cs_mem_used_bytes`/`cs_mem_total_bytes`。

**从源码构建**（Windows 上）

```bash
go build -ldflags="-H windowsgui -s -w" -o wallpaper-widget.exe ./cmd/widget
```

## 部署

### 服务端

- **Docker**（推荐）：`cd deploy && cp .env.example .env && docker compose up -d`，详见 `deploy/`。
- **systemd 裸机**：`deploy/compute-sentinel.service` + 二进制，见文件内注释。

### Agent 一键安装（Debian/Ubuntu 算力机）

**前置**：先在管理端创建 agent token——Web 管理界面（`http://<中心服务器IP>:18080`）→ 系统管理 → Agent Token → 新建，给新机器起名字并复制生成的 token（`csat_` 开头，只显示一次）。

然后在算力节点上执行（需 root；自动检测并安装缺失依赖 curl/git/golang）：

```bash
sudo bash <(curl -s https://raw.githubusercontent.com/hotyue/compute-sentinel/master/deploy/install-agent.sh)
```

脚本交互式询问 4 项输入：

| 输入项 | 说明 |
| --- | --- |
| 中心服务端地址 | 如 `http://192.168.1.100:18080`，必须以 `http://` 或 `https://` 开头 |
| Agent Token | 管理端提前创建的 token（`csat_` 开头） |
| agent_id | 回车默认用主机名，须全局唯一 |
| 上报间隔 | 回车默认 10s |

之后自动完成：克隆仓库构建 agent → 写 `/etc/cs-agent/config.yaml` →
写 systemd 服务并启动 → 确认首轮上报成功。

> 提示：若 raw.githubusercontent.com 返回旧版脚本（CDN 缓存）或网络受限，
> 先克隆再执行：
>
> ```bash
> git clone --depth 1 https://github.com/hotyue/compute-sentinel.git /tmp/cs
> sudo bash /tmp/cs/deploy/install-agent.sh && rm -rf /tmp/cs
> ```

### Agent 手动安装

详见 `docs/agent-debian.md`（含 token 签发、config.yaml、systemd、验证上线的完整步骤）。

### 常见问题

| 现象 | 原因/处理 |
| --- | --- |
| `config: parse config ... did not find expected alphabetic or numeric character` | config.yaml 的 url/token 行混入了异常字符（如终端插件把 URL 包成 `` @url:`...` ``）。`cat /etc/cs-agent/config.yaml` 检查，把 url 行改成纯地址后 `systemctl restart cs-agent` |
| journalctl 日志行尾被截断（`>`） | 用 `journalctl -u cs-agent -o cat -l` 查看完整日志 |
| 服务反复重启（status=1/FAILURE） | 前台跑 `/usr/local/bin/cs-agent -config /etc/cs-agent/config.yaml` 看完整报错 |
| 管理端看不到新机器 | 检查 `agent_id` 是否重复、token 是否被吊销；`journalctl -u cs-agent` 看上报是否报错 |
| 上报失败但 agent 不退出 | 正常，agent 本地缓存重发，网络恢复后自动补传 |

## 仓库结构

```
cmd/agent        agent 入口
cmd/server       服务端入口
cmd/widget       Windows 桌面悬浮插件（Win32 GDI 绘制，单文件）
cmd/dpapi-tool   Windows DPAPI 小工具（调试插件凭据加解密）
internal/collector   采集器（system / nvidia，GPU 适配器框架）
internal/pusher      上报（重试 + 本地缓存）
internal/api         HTTP API（ingest/鉴权/查询）+ VM 写入转换
internal/store       存储接口 + SQLite（元数据）+ VM 客户端
internal/auth        用户会话 + agent token
internal/alert       告警引擎（规则评估 + 状态机 + TG/Bark/HA 通知）
internal/report      日报引擎（节点配置 + 调度 + VM 聚合 + ASCII 渲染）
internal/config      agent 配置
deploy/            docker-compose、Dockerfile、systemd、agent 一键安装脚本
docs/              部署文档（agent 手动安装等）
web/               Vue3 + ECharts 单文件前端（CDN 引入，无构建步骤，服务端直接托管）
.github/workflows  CI（go vet + go test + linux 构建）
```

## 里程碑

- [x] M0 方案定稿 + 仓库骨架
- [x] M1 agent 系统指标 → server ingest → 存储 → 查询 API
- [x] M2 NVIDIA GPU 采集（利用率/显存/温度/功耗/时钟）
- [x] M3 告警引擎 + Bark / Telegram / Home Assistant 通道
- [x] Agent 一键安装脚本（Debian/Ubuntu：依赖自动安装 + systemd）
- [x] Web UI（Vue3 + ECharts：监控总览 / 告警 / 日报 / 系统管理）
- [x] 每日日报（Telegram ASCII 柱状图，逐节点配置）
- [x] Windows 桌面悬浮插件（半透明卡片，随 Release 分发 exe）
- [x] GitHub Actions CI（vet + test + linux 构建）
- [ ] M4 国产卡适配器（昇腾/寒武纪/摩尔线程等，按实机验证）
- [ ] M5 鉴权加固（TOTP 等）、OpenAPI 文档
- [x] CI 自动发布：打 `v*` 标签触发 —— test 门禁后交叉编译多架构二进制 + SHA256SUMS 进 GitHub Release，多架构镜像推 GHCR（`ghcr.io/hotyue/compute-sentinel:<版本>` 与 `:latest`）

## 参考

指标语义与字段命名参考 node_exporter / dcgm-exporter；GPU CLI 解析参考 SwanLab hardware probe。
