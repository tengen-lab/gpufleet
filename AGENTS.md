# AGENTS.md — gpufleet

多云 GPU 算力调度、Colab 窗口申请与保活、AutoDL 弹性租赁、以及容器端 Tailscale 自动组网控制面平台。

## 1. 模块分工边界

- **Go 控制面与 CLI**（归后端改动范围）：
  - `cmd/gpufleet/` — CLI 入口与常驻控制面服务（`serve [--require-auth]`, `status`, `reconcile`, `token <create|list|revoke>`, `api <guide|overview|nodes|stock|slots|provision|action|release|...>`, `colab`, `autodl`, `tailscale`）
  - `internal/config/` — 平台配置、环境变量（含 `GPUFLEET_API_KEY` / `GPUFLEET_API_KEYS`）与 1Password `op://` 引用解析（密钥仅驻留内存，禁止打印或落盘）
  - `internal/auth/` — Resend 邮箱 OTP 验证码与 Magic Link 登录、30 天滑动 HttpOnly Session、以及持久/环境变量 Agent API Keys（`gpf_`、`full`/`read` 作用域、SHA-256 存储）
  - `internal/colab/` — Google Colab 官方 `colab` CLI 封装与官方远程 MCP（`colaboratory.googleapis.com/mcp`）开卡客户端（复用 OAuth 凭据、`requestId` 幂等续等、孤儿接管 `AdoptOrphanSession`、Web OAuth 2 步重授权）、窗口调度与同窗 503 短路、防风控熔断器及双通道保活器（30s 降级快试）
  - `internal/autodl/` — AutoDL 官方开发者 OpenAPI 客户端（账户余额、多区库存雷达、容器实例 Pro 生命周期、弹性部署 ESD）
  - `internal/tailscale/` — Tailscale 官方 OAuth v2 API 客户端与容器友好型 `userspace-networking` 引导脚本生成器
  - `internal/fleet/` — 统一节点状态模型、优先级配额预留与故障降级 Waterfall 协调器、SSE 事件总线
  - `internal/server/` — REST JSON + SSE HTTP 服务、会话与 API Key 作用域中间件、OpenAPI 3.1 / Agent 手册自发现、云端凭据重连接口与静态 SPA 托管
- **Web 控制台**（归前端改动范围）：
  - `web/` — Vite + React + TypeScript 控制台
  - `docs/frontend-design-research.md` — 前端视觉与交互调研文档
- **共享契约（双方唯一依据）**：
  - [docs/architecture-and-api.md](docs/architecture-and-api.md)
  - [docs/autodl-api.md](docs/autodl-api.md)

## 2. 必须遵守的平台安全与风控规则

1. **Colab 严格只走官方通道（官方 `colab` CLI 子进程 + 可选官方远程 MCP `colaboratory.googleapis.com/mcp`）**：
   - 严禁用 Go HTTP 客户端直接请求未公开的 `colab.research.google.com/tun/m/*` 接口；官方公开托管的 `https://colaboratory.googleapis.com/mcp` 仅用于只读规格查询（`list_runtime_specs`）与带 UUIDv4 `requestId` 幂等的开卡（`create_runtime`），开出后立即由官方 `colab` CLI 接管会话与双通道保活。
   - 全局参数（`--auth`、`--config`）必须放在子命令之前；启动分配时必须注入 `COLAB_CLI_ASSIGN_RETRIES=0`。
   - 保持低频窗口节流（15 分钟栅格 + 候选项间隔 `>= 12s`），遇到 `401 / 403 / 412 / 429 / RESOURCE_EXHAUSTED / abusive / blocked` 立即触发硬熔断，停止重试。
   - **保活模块严禁拥有释放权限**：`KeepaliveSupervisor` 只能调用通过白名单限制的 `SafeKeepaliveCLI` 接口（仅限 `sessions`、`ls`、`exec`），结构上无法调用 `stop`。
2. **AutoDL OpenAPI 已知强制约定**：
   - `GET /api/v1/dev/instance/pro/snapshot` 与 `GET /api/v1/dev/instance/pro/status` 必须使用 URL Query String（`?instance_uuid=...`），不可把参数塞进 JSON Body。
   - 余额/价格均为**毫元（元 × 1000）整数**，可用余额按 `(assets - blocked_asset) / 1000.0` 计算。
   - **安全释放状态机**：释放或保存镜像前，必须先调 `power_off` 并轮询等待状态变为 `"shutdown"` 后再调 `release` / `image/save`。
   - **两套显卡标识不可混用**：容器实例 Pro 使用 `gpu_spec_uuid`（如 `v-48g`、`pro6000-p`）；库存与弹性部署使用 `gpu_name_set`（如 `"RTX 4090"`）。
3. **Tailscale 最小权限与零泄漏**：
   - OAuth Client Secret 仅留在本地控制机内存中换取短期 Access Token，只把 10 分钟一次性预授权 Ephemeral AuthKey 注入远端容器。
   - 容器（Colab / AutoDL）默认没有 `/dev/net/tun`，生成引导脚本必须支持 `--tun=userspace-networking` 配合本地 SOCKS5 / HTTP 代理。
   - 严禁向仓库提交任何真实 Token、OAuth Secret、私网 IP（如 `192.168.*`）或真实中继公网 IP。

## 3. 验证要求

- Go 代码：提交前必须通过 `go vet ./...` 与 `go test -race ./...`。
- 前端代码：提交前必须通过 `npm run build`（含 TypeScript 类型检查与 Vite 打包）。
- 禁止使用 shell heredoc（`<<`）或 here-string（`<<<`）。
