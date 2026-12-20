# compute-sentinel 算力服务器集中监控平台

B/S 架构的算力服务器集中监控：各服务器装轻量 agent 采集 CPU/GPU/温度/功耗等指标上报中心平台，平台提供 Web 监控 + 开放 API。Go 单二进制，agent 零运行时依赖。

> 状态：开发中。已完成 agent 采集（系统 + NVIDIA GPU）→ 服务端 ingest → VictoriaMetrics 存储 → 鉴权 + 查询 API → 告警引擎（TG/HA/Bark 通道）的端到端链路。Web UI 已有基础版（服务器总览 + 指标图表），告警管理界面与 CI 进行中。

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
- **server**：单二进制；管理员会话 + agent token 双轨鉴权；指标转 JSON line 写入 VictoriaMetrics；查询 API 透传 PromQL。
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
CS_ADMIN_PASSWORD=change-me-in-production \
./bin/cs-server.exe

# 3. 登录 Web API 签发 agent token，配到 agent 的 config.yaml，运行：
./bin/cs-agent.exe -config config.yaml        # 常驻，按 interval 上报
./bin/cs-agent.exe -config config.yaml -once  # 只采一轮，调试用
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

## API 一览（/api/v1）

| 端点 | 鉴权 | 说明 |
| --- | --- | --- |
| `POST /ingest` | agent token | 指标上报（JSON，多目标） |
| `POST /auth/login` `GET /auth/me` `POST /auth/logout` | — / 会话 | 管理员登录 |
| `GET/POST /admin/agent-tokens` `DELETE /admin/agent-tokens/{name}` | 管理员 | agent token 签发/吊销 |
| `GET/POST /admin/users` `POST /admin/users/{name}/password` | 管理员 | 用户与改密 |
| `GET /servers` | 管理员 | 在线服务器列表 |
| `GET /servers/{id}/query_range?metric=&start=&end=&step=` | 管理员 | 指标区间查询（代理 VM PromQL） |
| `GET /alert-rules` `GET /alert-events` | 会话 | 告警规则 / 事件列表 |
| `POST/PUT/DELETE /admin/alert-rules[/{id}]` | operator | 规则管理（PromQL 比较表达式 + for 持续时间 + 级别） |
| `POST/PUT/DELETE /admin/alert-channels[/{id}]` | operator | 通道管理（telegram / bark / homeassistant） |
| `POST /admin/alert-channels/{id}/test` | operator | 发送测试消息验证通道 |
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

可用指标（`cs_` 前缀）：`cpu_util_pct`、`mem_used_bytes`/`mem_total_bytes`、`swap_used_bytes`、`disk_used_pct`、`net_rx_bytes_total`/`net_tx_bytes_total`、`gpu_util_pct`、`gpu_temp_c`、`gpu_mem_used_bytes`/`gpu_mem_total_bytes`、`gpu_power_w`/`gpu_power_limit_w`、`gpu_ecc_errors`（均带 server 等标签）。

## 部署

- **Docker**（推荐）：`cd deploy && cp .env.example .env && docker compose up -d`，详见 `deploy/`。
- **systemd 裸机**：`deploy/compute-sentinel.service` + 二进制，见文件内注释。

## 仓库结构

```
cmd/agent        agent 入口
cmd/server       服务端入口
internal/collector   采集器（system / nvidia，GPU 适配器框架）
internal/pusher      上报（重试 + 本地缓存）
internal/api         HTTP API（ingest/鉴权/查询）+ VM 写入转换
internal/store       存储接口 + SQLite（元数据）+ VM 客户端
internal/auth        用户会话 + agent token
internal/alert       告警引擎（规则评估 + 状态机 + TG/Bark/HA 通知）
internal/config      agent 配置
deploy/            docker-compose、Dockerfile、systemd
docs/              部署/API/适配器开发文档（编写中）
web/               Vue3 + ECharts 前端（开发中）
```

## 里程碑

- [x] M0 方案定稿 + 仓库骨架
- [x] M1 agent 系统指标 → server ingest → 存储 → 查询 API
- [x] M2 NVIDIA GPU 采集（利用率/显存/温度/功耗/时钟）
- [x] M3 告警引擎 + Bark / Telegram / Home Assistant 通道
- [ ] M4 国产卡适配器（昇腾/寒武纪/摩尔线程等，按实机验证）+ 一键安装脚本
- [ ] M5 Web UI、鉴权加固、OpenAPI 文档、CI 发布

## 参考

指标语义与字段命名参考 node_exporter / dcgm-exporter；GPU CLI 解析参考 SwanLab hardware probe。
