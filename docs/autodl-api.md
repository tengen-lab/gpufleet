# AutoDL 开发者 API 接入参考

本文整理自 AutoDL 官方帮助文档与开源社区实测验证（基准 Host：`https://api.autodl.com`），是 `internal/autodl/` 的唯一接口依据。

---

## 1. 认证方式与三层产品权限边界

所有请求均在 HTTP Header 中携带控制台生成的开发者 Token（控制台 → 账号 → 设置 → 开发者 Token）：

```text
Authorization: <AUTODL_TOKEN>
Content-Type: application/json
```

AutoDL 算力产品按 API 可达性与账号资质分为三层：

| 产品形态 | API 支持情况 | 账号认证门槛 | 说明 |
|---|---|---|---|
| 普通容器实例 | **无官方 API** | — | 与物理机本地 NVMe 绑定，仅网页控制台操作 |
| **容器实例 Pro**（`instance/pro/*`） | 完整生命周期 API | 创建等写接口需**个人实名认证或企业认证**（列表/镜像只读可在未实名时调用） | 存算分离、按量计费、`create` 后自动开机 |
| **弹性部署 ESD**（`deployment/*`） | 副本集 / Job / 容器调度 | 部署资源读写需**企业认证**；**但区域 GPU 库存与镜像列表查询个人认证即可调用** | 支持 `ReplicaSet` / `Job` / `Container`、黑名单与复用池 |

> 未完成实名认证调用 `instance/pro/create` 会返回业务错误码 `TORealName`，调用方必须明确区分不可重试的资质错误与暂时无库存错误。

---

## 2. 核心端点总览

### 2.1 账户与存储（`common_api`）

| 能力 | 方法与路径 | 参数传递 | 关键请求 / 响应字段 |
|---|---|---|---|
| 查询钱包余额 | `POST /api/v1/dev/wallet/balance` | 空 Body | `data.assets`、`blocked_asset`、`accumulate`、`voucher_balance`（均以 **元×1000 整数** 表示） |
| 切换专用 NFS | `POST /api/v1/dev/exclusive_nfs/mount` | JSON Body | `data_center`、`mountable`（`1` 挂载 / `-1` 关闭，非布尔值） |

### 2.2 多区库存雷达（`machine`）

| 能力 | 方法与路径 | 参数传递 | 关键字段与注意事项 |
|---|---|---|---|
| 查询地区 GPU 库存 | `POST /api/v1/dev/machine/region/gpu_stock` | JSON Body | `region_sign`（必填）、`cuda_v_from`/`cuda_v_to`、`gpu_name_set`、`cpu_num_from`/`to`、`memory_size_from`/`to`、`price_from`/`to`（元×1000）。返回数组中每项以 GPU 名称为 key，含 `idle_gpu_num`、`total_gpu_num`、`chip_corp`、`cpu_arch`。注意库存按单卡口径统计，不保证多卡同机。 |

### 2.3 容器实例 Pro（`instance/pro/*`）

| 能力 | 方法与路径 | 参数传递 | 关键字段与说明 |
|---|---|---|---|
| 创建实例 | `POST /api/v1/dev/instance/pro/create` | JSON Body | `gpu_spec_uuid`、`req_gpu_amount` (1-4)、`image_uuid`、`expand_system_disk_by_gb` (0-500)、`cuda_v_from`、`data_center_list`、`instance_name`、`start_command`。`data` 直接返回 `instance_uuid` 字符串（如 `pro-76419909953e`）。**创建后会自动开机**。 |
| 实例详情快照 | `GET /api/v1/dev/instance/pro/snapshot` | **URL Query (`?instance_uuid=...`)** | 返回 `region_sign`、`payg_price`、`origin_pay_price`、`snapshot_gpu_alias_name`、`ssh_command`、`proxy_host`、`ssh_port`、`root_password`、`jupyter_domain`、`jupyter_token`、`service_6006_domain`、`service_6008_domain`、`usage_info`。 |
| 实例状态查询 | `GET /api/v1/dev/instance/pro/status` | **URL Query (`?instance_uuid=...`)** | `data` 为状态字符串：`starting` / `running` / `shutting_down` / `shutdown`。 |
| 实例列表 | `POST /api/v1/dev/instance/pro/list` | JSON Body | `page_index`、`page_size`。仅返回未释放实例。 |
| 开机实例 | `POST /api/v1/dev/instance/pro/power_on` | JSON Body | `instance_uuid`、`payload: "gpu"`（必填，暂不支持无卡开机）、可选 `start_command`（覆盖创建时命令）。响应 `data` 为 `{"description": "..."}`。 |
| 关机实例 | `POST /api/v1/dev/instance/pro/power_off` | JSON Body | `instance_uuid`。响应 `data` 为 `null`。 |
| 释放实例 | `POST /api/v1/dev/instance/pro/release` | JSON Body | `instance_uuid`。**要求实例必须先处于 `shutdown` 状态**。 |
| 保存镜像 | `POST /api/v1/dev/instance/pro/image/save` | JSON Body | `instance_uuid`、`image_name`。**要求实例必须先处于 `shutdown` 状态**；返回 `data.image_uuid` 为异步任务。 |
| 私有镜像列表 | `POST /api/v1/dev/instance/pro/image/private/list` | JSON Body | `page_index`、`page_size`。每条含 `image_uuid`、`name`、`status`、`image_size`、`create_at`。 |

### 2.4 弹性部署 ESD（`deployment/*`）

| 能力 | 方法与路径 | 参数传递 | 关键字段 |
|---|---|---|---|
| 私有镜像列表（ESD 版） | `POST /api/v1/dev/image/private/list` | JSON Body | 返回 `id`、`image_uuid`、`image_name`（注意与 Pro 版字段名 `name` 不同，且无 `status`） |
| 创建部署 | `POST /api/v1/dev/deployment` | JSON Body | `name`、`deployment_type` (`ReplicaSet` / `Job` / `Container`)、`replica_num`、`parallelism_num`、`reuse_container`、`container_template`（用 `dc_list` 与 `gpu_name_set`，`Container` 用单值 `cuda_v`，其他用 `cuda_v_from`/`cuda_v_to`） |
| 部署列表 | `POST /api/v1/dev/deployment/list` | JSON Body | `page_index`、`page_size`、`name`、`status`、`deployment_uuid` |
| 容器列表 | `POST /api/v1/dev/deployment/container/list` | JSON Body | `deployment_uuid`、`status`、`released` 等 |
| 容器事件流 | `POST /api/v1/dev/deployment/container/event/list` | JSON Body | `deployment_uuid`、`offset`、`page_index`、`page_size` |
| 停止指定容器 | `PUT /api/v1/dev/deployment/container/stop` | JSON Body | `deployment_container_uuid`、`decrease_one_replica_num`、`no_cache`、`cmd_before_shutdown` |
| 调整副本数 | `PUT /api/v1/dev/deployment/replica_num` | JSON Body | `deployment_uuid`、`replica_num` |
| 停止部署 | `PUT /api/v1/dev/deployment/operate` | JSON Body | `deployment_uuid`、`operate: "stop"` |
| 删除部署 | `DELETE /api/v1/dev/deployment` | JSON Body | `deployment_uuid` |
| 物理机黑名单 | `POST /api/v1/dev/deployment/blacklist` & `GET /api/v1/dev/deployment/blacklist` | POST JSON / GET 空参 | `deployment_container_uuid`、`expire_in_minutes` |
| 时长包概览 | `GET /api/v1/dev/deployment/ddp/overview` | URL Query (`?deployment_uuid=...`) | `total`/`balance` 单位为秒 |

---

## 3. 五个已实测确认的关键接口坑点

1. **金额单位全是毫元整数（元 × 1000）**：余额 `assets`、冻结 `blocked_asset`、价格 `price_from`/`price_to`、`payg_price` 都按千分之一元计算。真正可花金额是 `float64(assets - blocked_asset) / 1000.0`。
2. **`create` 成功即自动开机**：调完 `/instance/pro/create` 后实例会直接经历 `starting -> running`，不要再紧接着调 `/instance/pro/power_on`。
3. **官方 `GET` 文档示例与后端实现不一致**：`/instance/pro/snapshot` 和 `/instance/pro/status` 在文档里写了 JSON Body 示例，但后端实际只认 URL Query String；传 Body 会直接报 `RequestParameterIsWrong`。
4. **释放与保存镜像的强制前置状态机**：对 `running` 或 `shutting_down` 状态直接调 `release` 或 `image/save` 会 100% 被拒绝。必须严格走 `power_off` → 轮询 `status == "shutdown"` → `release` / `image/save`。
5. **两套完全不同的 GPU 标识体系**：
   - 容器实例 Pro 使用 `gpu_spec_uuid`（如 `h800`、`v-48g`、`pro6000-p`、`v-32g-p`、`v-48g-350w`、`5090-p`、`4090D`）。
   - 库存与 ESD 使用展示名数组 `gpu_name_set`（如 `"RTX 4090"`、`"RTX PRO 6000"`），两套值绝不能混传。

---

## 4. 常用区域代码与 CUDA 编码速查

- **常用地区代码（`data_center_list` / `dc_list` / `region_sign`）**：`westDC2`（西北企业区）、`westDC3`（西北B区）、`beijingDC1`（北京A区）、`beijingDC2`（北京B区）、`beijingDC3`、`beijingDC4`、`neimengDC1`、`neimengDC3`、`foshanDC1`、`chongqingDC1`、`yangzhouDC1`。
- **CUDA 编码**：去掉小数点的三位整数，如 `118`（11.8）、`121`（12.1）、`124`（12.4）、`128`（12.8）。选兼容需求的最低驱动版本即可，设得过高会收窄可调度机器范围。
