# gpufleet

个人多云 GPU 资源调度、Colab 保活与 Tailscale 自动组网平台（Go 1.26 控制面 + Web 控制台）。

## 核心能力

- **Google Colab 官方 CLI 调度与保活**：严格通过官方原生 `colab` CLI 子进程调用 `usage`、`sessions`、`new`、`ls`、`exec`、`stop`，内建 15 分钟窗口栅格、候选间隔节流与 `412/429` 硬熔断，保活器双通道探活且结构上无法误删实例。
- **AutoDL 开发者 OpenAPI 集成**：打通账户余额（毫元换算）、多区 GPU 库存实时扫描、容器实例 Pro 创建/快照/状态轮询/安全关机释放状态机、以及弹性部署（ESD）监控与控制。
- **容器友好型 Tailscale 自动入网**：通过 Tailscale OAuth v2 签发一次性 10 分钟预授权 Ephemeral AuthKey，针对无 `/dev/net/tun` 的 GPU 容器自动生成并执行 `userspace-networking`（`1055` SOCKS5 / `1056` HTTP 代理）引导，释放实例时同步清理设备。
- **统一需求槽位 Waterfall 协调器**：声明期望算力槽位（例如优先申请 Colab `G4/A100/H100`，不可用时按价格上限回退到 AutoDL 指定机型与区域），并提供 REST / SSE 实时事件流与 Web 控制台。

## 目录结构

- `cmd/gpufleet/` — CLI 与 HTTP 控制台服务入口
- `internal/config/` — 配置与 `op://` / 环境变量密钥加载
- `internal/colab/` — 官方 `colab` CLI 封装、窗口调度与保活守护
- `internal/autodl/` — AutoDL 官方开发者 API 客户端
- `internal/tailscale/` — Tailscale OAuth v2 API 与容器入网引导生成
- `internal/fleet/` — 多云节点协调、Waterfall 降级与 SSE 事件总线
- `internal/server/` — REST API + SSE 服务
- `docs/` — [架构与 API 契约](docs/architecture-and-api.md)、[AutoDL API 参考](docs/autodl-api.md)
- `web/` — Web 控制台（React + TypeScript + Vite）

## 快速启动（开发 / 演示模式）

```bash
go run ./cmd/gpufleet serve --demo --addr 127.0.0.1:8090
```
