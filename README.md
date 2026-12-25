# gpufleet

个人多云 GPU 资源调度、Colab 保活、AutoDL 弹性租赁、Tailscale 自动组网与 Resend 邮箱登录控制平台（Go 1.26 控制面 + Web 控制台，`github.com/tengen-lab/gpufleet`）。

## 核心能力

- **Google Colab 官方 MCP 开卡 + CLI 双通道保活**：支持通过 Google 官方远程托管 MCP（`https://colaboratory.googleapis.com/mcp`，设置 `COLAB_MCP_PROJECT` 即自动启用，复用现有 `colab` CLI 的 Google OAuth 登录态与 UUIDv4 `requestId` 幂等续等）高效开卡，开出后自动收编交由官方 `colab` CLI 接管后续 `ls`/`exec` 双通道保活、Tailscale 注入与释放；也可通过 `COLAB_PROVISION_MODE=cli|mcp|mcp_then_cli` 灵活切换。内建按槽位优先级排序与并发配额预留、孤儿（`[?]`）算力自动收编、15 分钟窗口栅格 + 同窗 503 短路 + 超时 503 后 18s 幽灵分配检查、`403/412/429/RESOURCE_EXHAUSTED` 硬熔断、以及 30s 降级快试双通道保活器。
- **平台 Resend 邮箱登录 + Agent API Key 双模鉴权**：
  - 浏览器端：Resend HTTP API 发送 6 位数字验证码与一键 Magic Link，支持 30 天 HttpOnly Cookie 滑动自动续期及过期原位弹窗。
  - Agent / 自动化端：支持通过 `gpufleet token create`、Web 面板或环境变量 `GPUFLEET_API_KEY` / `GPUFLEET_API_KEYS` 签发带 `full`（读写）或 `read`（只读）作用域的 `Bearer` / `X-API-Key` 令牌；内置 `GET /api/v1/openapi.json`、`GET /api/v1/agent-guide?format=markdown` 接口自发现，以及 `gpufleet api` 远程 CLI 客户端。
  - 云端凭据：Web 端提供 2 步 Google OAuth 重授权与 AutoDL / Tailscale 凭据在线轮换。
- **AutoDL 开发者 OpenAPI 集成**：打通账户余额（毫元换算）、多区 GPU 库存实时扫描、容器实例 Pro 创建/快照/状态轮询/安全关机释放状态机、以及弹性部署（ESD）监控与控制。
- **容器友好型 Tailscale 自动入网**：通过 Tailscale OAuth v2 签发一次性 10 分钟预授权 Ephemeral AuthKey，针对无 `/dev/net/tun` 的 GPU 容器自动生成并执行 `userspace-networking`（`1055` SOCKS5 / `1056` HTTP 代理）引导，释放实例时同步清理设备。
- **统一需求槽位 Waterfall 协调器**：声明期望算力槽位（例如优先申请 Colab `G4/A100/H100`，不可用时按价格上限回退到 AutoDL 指定机型与区域），并提供 REST / SSE 实时事件流与 Web 控制台。

## 目录结构

- `cmd/gpufleet/` — CLI 与 HTTP 控制台服务入口
- `internal/config/` — 配置与 `op://` / 环境变量密钥加载
- `internal/auth/` — Resend 邮箱 OTP + Magic Link 认证与滑动 Session 管理
- `internal/colab/` — 官方 `colab` CLI 封装、窗口调度、孤儿接管、保活守护与 Web OAuth 重授权
- `internal/autodl/` — AutoDL 官方开发者 API 客户端
- `internal/tailscale/` — Tailscale OAuth v2 API 与容器入网引导生成
- `internal/fleet/` — 多云节点协调、优先级配额预留与 Waterfall 降级、SSE 事件总线
- `internal/server/` — REST API + SSE 服务与认证中间件
- `docs/` — [架构与 API 契约](docs/architecture-and-api.md)、[AutoDL API 参考](docs/autodl-api.md)
- `web/` — Web 控制台（React + TypeScript + Vite）

## 快速启动（开发 / 演示模式）

```bash
go run ./cmd/gpufleet serve --demo --require-auth --addr 127.0.0.1:8090
```

## Agent 与脚本调用

1. **环境变量静态密钥**（适合 Docker / CI，启动即用）：
   ```bash
   export GPUFLEET_API_KEY="your-secret-token"
   # 或区分只读/读写多密钥：GPUFLEET_API_KEYS="observer:read:tok1,orchestrator:full:tok2"
   ```
2. **命令行签发持久化 `gpf_` Key**（仅存 SHA-256 哈希）：
   ```bash
   gpufleet token create --name claude-code --scope full --ttl-days 90
   ```
3. **Agent 自发现与远程 CLI / curl 调用**：
   ```bash
   # 读取面向 Agent 的规范说明（JSON 或 Markdown）与 OpenAPI 3.1.0 Schema
   curl -fsSL http://127.0.0.1:8090/api/v1/agent-guide?format=markdown
   curl -fsSL http://127.0.0.1:8090/api/v1/openapi.json

   # 直接使用 Bearer / X-API-Key 调用 REST API
   curl -fsSL -H "Authorization: Bearer $GPUFLEET_API_KEY" http://127.0.0.1:8090/api/v1/overview

   # 或使用内置远程客户端（读取 GPUFLEET_URL 与 GPUFLEET_API_KEY）
   GPUFLEET_API_KEY="gpf_..." gpufleet api overview
   GPUFLEET_API_KEY="gpf_..." gpufleet api stock --regions westDC2,westDC3
   GPUFLEET_API_KEY="gpf_..." gpufleet api provision --provider autodl --gpu v-48g --region westDC2 --name worker-1 --max-price 2.8
   GPUFLEET_API_KEY="gpf_..." gpufleet api release --id autodl:pro-xxx
   ```

## Docker / GHCR 部署（推荐）

仓库已配置 GitHub Actions 自动构建 `linux/amd64` + `linux/arm64` 多架构镜像并推送至 `ghcr.io/tengen-lab/gpufleet`：

```bash
docker compose up -d
# 或快速无凭据演示模式：
docker run --rm -p 127.0.0.1:8090:8090 ghcr.io/tengen-lab/gpufleet:latest serve --demo --require-auth --web-dir /srv/gpufleet/web
```

### 容器化运维关键点

1. **无头 Linux Keyring 持久化**：容器内预装官方 `google-colab-cli==0.8.1` 与 `keyrings.alt==5.0.2`（`PYTHON_KEYRING_BACKEND=keyrings.alt.file.PlaintextKeyring`，数据置于 `/data/xdg`，宿主挂载 `./data:/data`）。首次使用或 OAuth 过期时，直接打开 Web 控制台 **凭据与登录** 抽屉完成 2 步 Google 授权后，凭据会安全落盘到持久化卷，重启不丢失。
2. **官方 Colab MCP 推荐配置**：在个人 GCP 项目启用 `colaboratory.googleapis.com` 并为登录账号授予 `roles/mcp.toolUser` 后，只需在 `.env` / Compose 中设置 `COLAB_MCP_PROJECT=<你的GCP项目ID>`（默认 `COLAB_PROVISION_MODE=auto` 即优先走 MCP 开卡 + CLI 接管，可用 `gpufleet colab specs` 检验连通性与可用 GPU 规格）。
3. **网络出口与风控建议**：若将容器部署在家宽 NAS / PVE，可直接出网；若部署在机房云主机，建议在 `docker-compose.yml` 取消 `HTTPS_PROXY` 注释将 Colab CLI / MCP 流量经住宅代理出口路由，`NO_PROXY` 绕行 `api.autodl.com` 与 `api.resend.com`。
