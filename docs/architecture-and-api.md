# gpufleet 系统架构与 HTTP/SSE v1 契约

本文档是 Go 控制面（`internal/server`、`internal/fleet`）与 Web 控制台（`web/`）之间冻结的接口契约。默认监听地址：`127.0.0.1:8090`（启用 CORS 供 Vite 开发代理及本地调试）。

---

## 1. 多云接入原则

| 平台 | 接入通道 | 防风控与可靠性策略 |
|---|---|---|
| **Google Colab** | 官方 `colab` CLI 子进程（`usage`, `sessions`, `new`, `ls`, `exec`, `stop`） | 绝不直连未公开的 `/tun/m/*`；强制 `COLAB_CLI_ASSIGN_RETRIES=0`；15 分钟窗口栅格 + 同窗 503 短路 + 20s+ 超时 503 后等待 18s 检查幽灵分配 + 孤儿（`[?]`）优先接管 + 高优主训槽位并发配额预留；`403/412/429` 硬熔断；Google OAuth 过期独立识别走 Web Re-Auth；保活器 30s 降级快试且物理隔离 `stop` |
| **AutoDL** | 官方开发者 OpenAPI（`https://api.autodl.com/api/v1/dev/*`） | 毫元精度计算可用余额与价格上限；`GET` 严格走 Query String；释放统一走 `power_off -> shutdown -> release` 安全状态机 |
| **Tailscale** | 官方 OAuth v2 API + 容器端 `tailscaled` | 本地 OAuth Client 换取短期 Access Token，签发 10 分钟一次性预授权 Ephemeral AuthKey；容器内自动使用 `--tun=userspace-networking`（`1055` SOCKS5 / `1056` HTTP 代理）；释放节点时同步从 tailnet 删除设备 |

---

## 2. REST API（Prefix: `/api/v1`）

> 契约约定：所有接口返回的列表 / 数组字段在空状态时统一序列化为 `[]`，绝不返回 `null`。

### 2.1 `GET /api/v1/health`

```json
{
  "ok": true,
  "version": "0.1.0",
  "uptime_sec": 42,
  "demo_mode": false
}
```

### 2.2 `GET /api/v1/overview`

返回聚合燃烧率、各平台账户余额、节点计数与 Colab 窗口调度状态。

```json
{
  "updated_at": "2026-12-06T01:00:00+08:00",
  "demo_mode": false,
  "burn_rate": {
    "cny_per_hour": 2.48,
    "colab_cu_per_hour": 5.46
  },
  "counts": {
    "online_nodes": 3,
    "total_nodes": 3,
    "desired_slots": 3,
    "satisfied_slots": 2,
    "healthy_keepalives": 2,
    "tailnet_online": 3,
    "total_vram_gb": 92
  },
  "colab": {
    "channel": "colab-cli",
    "configured": true,
    "auth_status": "ok",
    "balance_cu": 2006.72,
    "rate_cu_per_hr": 5.46,
    "active_assignments": 2,
    "max_active_sessions": 3,
    "reserved_slots": 1,
    "circuit_breaker_tripped": false,
    "circuit_breaker_reason": "",
    "window_index": 14,
    "next_window_at": "2026-12-06T01:15:22+08:00",
    "pacing_grid_sec": 900,
    "min_probe_gap_sec": 12
  },
  "autodl": {
    "channel": "openapi",
    "configured": true,
    "available_yuan": 248.50,
    "assets_milli_yuan": 250000,
    "blocked_milli_yuan": 1500,
    "voucher_yuan": 20.0,
    "active_instances": 1
  },
  "tailscale": {
    "channel": "oauth-v2+userspace",
    "configured": true,
    "tailnet": "-",
    "online_gpu_devices": 3
  }
}
```

### 2.3 `GET /api/v1/nodes`

返回 `{"nodes": Node[]}`。单个 `Node` 结构如下：

```json
{
  "id": "colab:hub-xq-l4-2",
  "name": "hub-xq-l4-2",
  "provider": "colab",
  "provider_id": "gpu-l4-s-ass1b0-example",
  "slot_id": "slot-evaluator",
  "role": "evaluator",
  "status": "running",
  "gpu_model": "NVIDIA L4",
  "gpu_count": 1,
  "vram_gb": 22,
  "region": "colab-managed",
  "machine_shape": "Standard",
  "cost_per_hour": 2.73,
  "currency": "CU",
  "ssh_command": "",
  "jupyter_url": "",
  "keepalive": {
    "enabled": true,
    "state": "OK",
    "last_ls_at": "2026-12-06T00:58:00Z",
    "last_exec_at": "2026-12-06T00:55:00Z",
    "ls_ok_count": 48,
    "exec_ok_count": 10,
    "consecutive_failures": 0,
    "lost_streak": 0,
    "last_error": ""
  },
  "tailscale": {
    "enabled": true,
    "ip": "100.80.12.34",
    "hostname": "gpufleet-colab-l4-2",
    "device_id": "dev-123",
    "online": true,
    "mode": "userspace",
    "relay": "derp-gz",
    "last_seen_at": "2026-12-06T00:58:10Z"
  },
  "lifecycle_step": "",
  "created_at": "2026-12-05T12:50:19Z"
}
```

- `provider` 取值：`"colab"` | `"autodl"`
- `status` 取值：`"starting"` | `"running"` | `"shutting_down"` | `"shutdown"` | `"degraded"` | `"lost"`
- `lifecycle_step` 用于前端步进展示，如 AutoDL 安全释放时为 `"power_off"` → `"shutting_down"` → `"shutdown"` → `"releasing"` → `"released"`。

### 2.4 `POST /api/v1/nodes/provision`

手动按需开通单节点并可选自动加入 Tailscale。

请求：
```json
{
  "provider": "autodl",
  "name": "xq-burst-4090",
  "role": "actor",
  "gpu_spec": "v-48g",
  "region": "westDC2",
  "image_uuid": "base-image-l2t43iu6uk",
  "max_price_yuan_per_hr": 2.8,
  "high_mem": false,
  "join_tailscale": true,
  "tailscale_tags": ["tag:homelab"],
  "bootstrap_cmd": ""
}
```

响应 (`201 Created`):
```json
{
  "ok": true,
  "node": { "...": "Node" },
  "bootstrap_script": "#!/usr/bin/env bash ..."
}
```

### 2.5 `POST /api/v1/nodes/{id}/action`

对指定节点执行生命周期动作。

请求：
```json
{
  "action": "safe_release"
}
```
支持动作：`"power_on"` | `"power_off"` | `"safe_release"` | `"ping_keepalive"` | `"rejoin_tailscale"`。

响应 (`200 OK`):
```json
{
  "ok": true,
  "action": "safe_release",
  "node": { "...": "Node" },
  "steps": ["power_off requested", "status=shutdown confirmed", "instance released", "tailscale device removed"]
}
```

### 2.6 `GET /api/v1/pools/stock`

Query 参数：`?regions=westDC2,westDC3,beijingDC2,neimengDC1`（省略时使用配置默认区域）。

响应：
```json
{
  "checked_at": "2026-12-06T01:00:00+08:00",
  "autodl_stock": [
    {
      "region": "westDC2",
      "gpu_model": "RTX 4090",
      "spec_uuid_hint": "v-48g",
      "idle_gpus": 42,
      "total_gpus": 512,
      "chip_corp": "nvidia",
      "cpu_arch": "x86",
      "checked_at": "2026-12-06T01:00:00+08:00"
    }
  ],
  "colab_probes": [
    {
      "gpu": "G4",
      "high_mem": false,
      "last_probe_at": "2026-12-06T00:46:10+08:00",
      "last_outcome": "503 Service Unavailable",
      "elapsed_ms": 31200
    }
  ]
}
```

### 2.7 `GET /api/v1/slots` 与 `PUT /api/v1/slots`

声明式期望算力槽位与有序回退链（Waterfall）。

```json
{
  "slots": [
    {
      "id": "slot-learner",
      "role": "learner",
      "priority": 100,
      "reserve_colab_quota": true,
      "target_count": 1,
      "candidates": [
        {"provider": "colab", "gpu": "G4", "high_mem": false},
        {"provider": "colab", "gpu": "A100", "high_mem": true},
        {"provider": "colab", "gpu": "H100", "high_mem": false},
        {"provider": "autodl", "gpu": "v-48g", "region": "westDC2", "max_price_yuan": 2.8}
      ],
      "join_tailscale": true,
      "keepalive_enabled": true,
      "assigned_node_ids": [],
      "state": "hunting",
      "last_attempt_at": "2026-12-06T00:49:24+08:00",
      "last_error": "Colab pools returned 503; waiting next window"
    }
  ]
}
```

### 2.8 `POST /api/v1/reconcile`

立即执行一轮协调（不等待下一个定时 Tick）。返回 `{"ok": true, "reconciled_at": "...", "actions": string[]}`。

### 2.9 `GET /api/v1/tailscale/devices` 与 `POST /api/v1/tailscale/bootstrap-preview`

- `GET /api/v1/tailscale/devices` 返回 `{"devices": [...]}`（含 `id`, `hostname`, `name`, `ip`, `tags`, `ephemeral`, `online`, `last_seen`, `client_version`）。
- `POST /api/v1/tailscale/bootstrap-preview` 请求 `{"hostname": "gpufleet-node-1", "provider": "autodl", "tags": ["tag:homelab"], "socks5_port": 1055, "http_proxy_port": 1056}`，返回 `{"shell_script": "...", "colab_python": "..."}`（包含占位 AuthKey，**preview 接口绝不签发或回显真实 AuthKey**）。

### 2.10 `GET /api/v1/events` 与 `GET /api/v1/events/recent`

- `GET /api/v1/events/recent` 返回 `{"events": FleetEvent[]}`（最近 500 条以内）。
- `GET /api/v1/events` 为 SSE 长连接（`Content-Type: text/event-stream`），推送 `event: fleet_event`：

```json
{
  "id": 104,
  "ts": "2026-12-06T01:00:02Z",
  "kind": "keepalive_ok",
  "provider": "colab",
  "node_id": "colab:hub-xq-l4-2",
  "slot_id": "slot-evaluator",
  "level": "info",
  "message": "colab ls & exec heartbeat OK",
  "detail": "ls_ok=48 exec_ok=10"
}
```

### 2.11 平台邮箱登录与过期原位续期（Resend OTP + Magic Link）

当 `auth.enabled = true`（配置 `RESEND_API_KEY` / `GPUFLEET_ALLOWED_EMAILS` / `GPUFLEET_AUTH_ENABLED=true` 或启动 `--require-auth`）时，`/api/v1/health` 与 `/api/v1/auth/*` 外的所有 API 均受会话保护：

- `GET /api/v1/auth/session`：返回 `authenticated`, `auth_required`, `session_expired`, `expired_email`, `user`, `expires_at`, `resend_configured`, `demo_mode`；若已登录且经过 >=25% 有效期（默认 30 天滑动窗口），自动在响应头下发续期 `Set-Cookie: gpufleet_session=...`。
- `POST /api/v1/auth/send-code` (`{"email": "..."}`)：首名验证邮箱自动入驻（若未配置静态 `allowed_emails`），触发 Resend 邮件同时发送 6 位数字验证码与 Magic Link（`--demo` 且未配 Resend Key 时返回 `demo_code`）。
- `POST /api/v1/auth/verify-code` (`{"email": "...", "code": "123456"}`)：校验成功下发 `HttpOnly; SameSite=Lax` 会话 Cookie。
- `GET /api/v1/auth/verify?token=...`：邮件内 Magic Link 一键直登并 `302` 重定向至 `/`。
- `POST /api/v1/auth/refresh` / `POST /api/v1/auth/logout`。
- 受保护接口检测到曾签发且签名合法但已过期/注销的 Cookie 时返回 `HTTP 401`：`{"ok": false, "error": "authentication required", "code": "session_expired", "session_expired": true, "expired_email": "..."}`，方便前端在不卸载当前页草稿的前提下原位弹出邮箱验证码续期窗。

### 2.12 云端凭据健康与 Colab OAuth 过期重连

- `GET /api/v1/providers/auth`：聚合检测 Colab OAuth（`ok | expired | awaiting_code | unconfigured | error`）、AutoDL OpenAPI Token 与 Tailscale OAuth 凭据健康状态。
- `POST /api/v1/providers/colab/auth/start` (`{"force": bool}`)：拉起官方 Google OAuth `InstalledAppFlow`（`REMOTE_REDIRECT_URI`），返回可直接打开授权的 `auth_url`。
- `POST /api/v1/providers/colab/auth/complete` (`{"code": "..."}`)：提交 Google 返回的 authorization code，写入本地 keyring 后自动运行 `colab usage` 验证并恢复 `WindowScheduler` 探测许可。
- `PUT /api/v1/providers/credentials`：在线热更新内存中的 AutoDL Token 或 Tailscale OAuth 凭据（不落盘明文、不重启服务）。

### 2.13 Agent API Keys、作用域与自发现接口

除面向浏览器用户的 Resend 邮箱 OTP Cookie 会话外，控制面支持直接面向自主 Agent、脚本与 CI 的持久/环境变量 API Key 鉴权与接口自发现。

- **认证请求头**（二选一）：
  - `Authorization: Bearer <token>`
  - `X-API-Key: <token>`
- **两种来源**：
  1. **托管持久化 Key**：由 `gpufleet token create` 或 `POST /api/v1/auth/keys` 签发，固定前缀 `gpf_`，服务端仅将 SHA-256 哈希写入 `auth.state.json`（明文仅创建时返回一次），支持通过 Web 或 API 吊销。
  2. **环境变量静态 Key**：通过 `GPUFLEET_API_KEY`（默认 `full`）或 `GPUFLEET_API_KEYS="ci-ro:read:<tok>,agent:<tok>"`（或 `op://` 引用）注入内存，`source="env"` 不可通过 API 吊销。
- **双作用域（Scope）**：
  - `read`：仅允许只读 `GET` 接口（含 `/api/v1/nodes/{id}` 与 SSE `/api/v1/events`）；调用任何变更接口或 `/api/v1/auth/keys*` 返回 `HTTP 403`：
    ```json
    {"ok": false, "error": "insufficient scope: full access required", "code": "insufficient_scope"}
    ```
  - `full`：完整读写及 API Key 管理权限。
  - 无效或已吊销的 API Key 固定返回 `HTTP 401` 且 `session_expired: false`，绝不触发浏览器续期弹窗。
- **`GET /api/v1/auth/session` 扩展字段**（兼容旧前端可选读取）：
  - 新增可选字段：`auth_method`（`"session" | "api_key" | "none"`）、`scope`（`"full" | "read"`）、`key_id`。
- **API Key 管理接口**（均需 `full` 权限）：
  - `GET /api/v1/auth/keys`：返回 `{"keys": APIKey[]}`（空状态返回 `[]`）：
    ```json
    {
      "keys": [
        {
          "id": "key_a1b2c3d4e5f6",
          "name": "claude-code",
          "prefix": "gpf_9f3c1e2a...",
          "scope": "full",
          "source": "managed",
          "created_by": "ops@example.com",
          "created_at": "2026-12-06T02:00:00Z",
          "expires_at": "",
          "last_used_at": "2026-12-06T02:10:00Z"
        }
      ]
    }
    ```
  - `POST /api/v1/auth/keys`：请求 `{"name": "claude-code", "scope": "full", "ttl_days": 0}`（`scope` 默认 `"full"`，`ttl_days=0` 永不过期）；返回 `201 Created`：`{"ok": true, "token": "gpf_...", "key": { "...": "APIKey" }}`。
  - `DELETE /api/v1/auth/keys/{id}`：吊销托管 Key，返回 `200 {"ok": true}`（静态 `env` Key 返回 `400`，不存在返回 `404`）。
- **单节点与 Agent 自发现接口**：
  - `GET /api/v1/nodes/{id}`（`read`）：查询单节点详情 `{"ok": true, "node": Node}`（不存在返回 `404`）。
  - `DELETE /api/v1/nodes/{id}`（`full`）：REST 语义化安全释放节点，等价于 `POST /api/v1/nodes/{id}/action` `{"action": "safe_release"}`。
  - `GET /api/v1/openapi.json`（公开）：返回 OpenAPI 3.1.0 JSON 规范。
  - `GET /api/v1/agent-guide`（公开）：返回供 Agent 阅读的结构化 JSON；传入 `?format=markdown` 或 `Accept: text/markdown` 返回纯 Markdown 快速上手手册。
