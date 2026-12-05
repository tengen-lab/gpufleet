# gpufleet 控制台前端设计调研

给接手 `web/` 的人看：参考了谁、学了什么、避开了什么，以及 gpufleet 控制台自己的样子是怎么定下来的。接口一律以 [architecture-and-api.md](architecture-and-api.md) 为准，本文只管视觉与交互。

## 1. 参考来源（2026-12-06 查看）

| 来源 | 怎么看的 | 值得学 | 不学 |
|---|---|---|---|
| `tengen/hub`（天元训练实况，同一作者） | 读了 `web/style.css`、`shell.tsx`、`store.ts`、`components/kpi.tsx` 和 `docs/frontend-design-notes.md` | 字体不下载，系统宋体 / 黑体 / 等宽三套栈；直角、细线分隔，不堆卡片；**每种颜色只做一件事**（朱砂只给最强和危险，青瓷只给正常）；数字等宽右对齐；示例数据有常驻横幅，永不与真实数据混排；配色三态（跟随系统 / 浅 / 深）在首帧前套用，避免闪烁；样式集中在一个手写 CSS 文件，图表手写 SVG，不引组件库 | 宣纸、印章、棋盘这套“棋谱书”形象属于天元，gpufleet 不照搬；宋体标题适合阅读站，不适合仪表 |
| `tengen/board`（实验看板，同一作者） | 读了 `site/style.css`、`README.md` | 中英混排的高密度表格；`.num` 统一走等宽 + `tabular-nums`；状态徽章用“浅底 + 深字”而不是整块饱和色；空状态写明“为什么空”，不放插画 | 10px 圆角卡片和胶囊按钮偏通用 SaaS，控制台不用 |
| Oxide Computer Console（`console-preview.oxide.computer`，公开的模拟数据预览） | 用无头浏览器看了 Projects 与 Utilization 两页并截图（Instances 两个页面在等待时间内没有渲染出内容，未计入） | 默认深色石墨底（实测 `oklch(0.162 0.01 260)`），正文浅灰而非纯白；**表头和字段名用等宽大写小字**（`NAME`、`PROVISIONED`），数据用正文字体，两种字形一眼分出“标签”和“值”；1px 细线表格，几乎无阴影；容量条把“已用 / 可用”拆成两段并在下方写明两个数；唯一强调色（绿）只用于当前位置和主操作 | Utilization 顶部仍是三张并排大卡，接近我们要避免的“首行四卡”；图标较多，我们的密度更高，用文字标签替代 |
| Fly.io Dashboard | 登录后才能看，**未看页面**；只读了 changelog 与社区帖（经搜索）：Machines 列表加了复制按钮和移动端适配、Logs 改为 Monitoring 页、2026 年一条“dashboard 对人和 agent 都更易读” | 每个可复制的值旁边都有复制按钮；日志和机器列表放在同一页互相跳转 | — |
| Modal Dashboard | 登录后才能看，**未看页面**；只读了官方 product updates 博客（经搜索）：刷新了可视化配色、加了浅色模式、Logs v2 按时间区间筛选、容器级实时剖析 | 日志按来源和时间过滤是一等公民；GPU 用量直接用“H100 × 74”这种型号 × 数量写法 | 营销站的渐变和大标题 |
| 工业 HMI（ISA-101 高性能人机界面）、飞行甲板与配电调度盘 | 凭已有了解，本次**未重新查阅原文** | 底色中性灰，**彩色只留给异常**：正常运行不刷绿，告警才上色；指示灯有固定位置，靠“亮 / 灭 / 颜色”读状态；模拟量用横向标尺 + 刻度，不用仪表盘指针；危险操作需二次确认并显示联锁条件 | 拟物金属质感、仿真旋钮 |

## 2. 拒绝的通用套路

1. **不做紫靛渐变卡片。** 全站没有渐变填充，唯一的“图案”是演示模式的警示斜纹。
2. **不做空洞的 Hero 横幅。** 首屏第一行就是数据：燃烧率、余额、显存、tailnet、熔断盾牌。
3. **不做“首行四张数据卡 + 装饰迷你图”。** 顶部是一条连续的仪表带（像配电柜面板上的一排表头），格与格之间是 1px 竖线，不是四张浮起的卡片；没有不表达任何量的装饰折线。
4. **不套通用模板。** 不用 Tailwind、组件库、图标库；每个组件为这份契约设计：瀑布链是真实回退顺序，库存矩阵是区域 × 型号，步进器就是 AutoDL 释放状态机。
5. **不让颜色当装饰。** 绿色不是品牌色，只在“正常运行”时出现；正常状态大量存在时，界面整体仍是中性的灰与墨。
6. **页面上不放解释性文字。** 状态靠灯、刻度、虚线、删除线、锁来表达：熔断档位画斜纹，未启用的标记加删除线，直接 release 画成一条被锁住的红色虚线，满足 `status == shutdown` 后变成解锁的绿色实线。需要解释的规则只放在 `title` 悬停提示和本文档里；空状态只写“无节点”“无会话”这类短词。（2026-12-06 用户要求）

## 3. gpufleet 的样子：配电柜面板

**比喻。** 控制台是一面配电调度柜：顶上一排表头读总量，中间是一路一路的“回路”（槽位、Colab 窗口、节点、库存），每一路有编号、指示灯和刻度；右下角是一条打印纸带一样的事件流。

### 3.1 配色（浅色“雪花石膏面板” / 深色“碳石墨机架”，默认跟随系统，可手动切换）

| Token | 浅色 | 深色 | 只用于 |
|---|---|---|---|
| `--bg` | `#ECE9E1` | `#111213` | 面板底 |
| `--well` | `#E3DFD4` | `#0B0C0D` | 下沉的读数井（瀑布链、矩阵、纸带） |
| `--face` | `#F6F4EF` | `#191B1D` | 抽屉、检视器、输入框面 |
| `--ink` / `--ink-2` / `--ink-3` | `#1A1A18` / `#4A4842` / `#66635B` | `#E6E3DA` / `#ABA79C` / `#8A877E` | 正文三级 |
| `--rule` / `--rule-2` | `#D0CBBD` / `#A09A8A` | `#26292B` / `#3E4245` | 细线、刻度 |
| `--ok` | `#1C7A4B` | `#4ED18A` | 运行中、保活 OK、熔断器闭合 |
| `--warn` | `#A15F00` | `#F0B13C` | 需要留意：搜寻中、启动中、降级、窗口等待、价格逼近上限 |
| `--crit` | `#BF311E` | `#FF6B4E` | 熔断跳闸、失联、危险操作（释放） |
| `--mesh` | `#0D6C84` | `#4AC2DA` | 只给 Tailscale：100.x IP、DERP 中继、tailnet 在线 |
| 警示斜纹 | `--warn` 与 `--ink` 45° 相间 | 同左 | 只给演示 / 模拟模式横幅与徽标 |

- 主操作按钮是**实心墨色**，不是彩色；危险操作是 `--crit` 描边，确认后才实心。
- Colab 与 AutoDL 不靠颜色区分，靠固定的两字母铭牌 `CB` / `AD`（等宽、细框），颜色留给状态。
- 计价单位明确分开：AutoDL 写 `¥`，Colab 写 `CU`，从不相加。

### 3.2 字体（不下载任何字体）

- **等宽（数据）**：`"SF Mono", "JetBrains Mono", "Cascadia Mono", "Roboto Mono", Menlo, Consolas, "PingFang SC", monospace`，开启 `tabular-nums` 与 `slashed-zero`，所有数字、ID、命令、IP、时间都用它。
- **黑体（说明）**：`"PingFang SC", "Hiragino Sans GB", "Noto Sans SC", "Microsoft YaHei", system-ui, sans-serif`。
- **标签**：学 Oxide，用等宽大写英文代号 + 中文名，例如 `SLOTS 槽位`、`IDLE/TOTAL 空闲/总数`，字号 11px、字距 0.08em。
- 字号阶梯：11 / 12 / 13（正文基准）/ 15 / 20 / 28（顶栏主读数）。不用宋体：天元是“书”，gpufleet 是“仪表”。

### 3.3 网格与线

- 4px 基准单位；面板之间只用 1px 细线，**不用阴影，不用圆角**（只有指示灯是圆的）。
- 每个区块的页眉是一条“回路铭牌”：`01` 编号 · 英文代号 · 中文名 · 右侧元信息（更新时间、接口路径）。接口路径直接写在铭牌上（如 `GET /api/v1/slots`），读者知道这块数据从哪来。
- 读数井内铺 8px 微网格（对比度很低的 1px 线），只在可视化区域出现，提示“这里是刻度空间”。
- 桌面 12 栏；1100px 以下变为单栏，顶栏仪表带横向折行而不是滚动；390px 宽时表格横向滚动、抽屉全屏。

### 3.4 指示灯（LED）编码

| 灯 | 含义 |
|---|---|
| 实心绿 | running / OK / 在线 / 熔断器闭合 |
| 实心琥珀，慢呼吸（2.4s） | 进行中：starting、hunting、shutting_down、窗口等待 |
| 实心琥珀，不动 | degraded、保活连续失败 1–2 次 |
| 实心红，不闪 | lost、熔断跳闸（报警不闪，避免告警疲劳，靠位置和文字说明） |
| 空心灰圈 | shutdown、未启用、未配置 |
| 青色环 | tailnet 在线（只出现在 Tailscale 相关位置） |

指示灯旁永远跟一个文字状态，颜色不单独承载信息（色盲友好）。

### 3.5 动效（只为“有事发生”而动）

- **心跳**：保活 `colab ls`（3 分钟）或 `colab exec`（15 分钟）成功时，对应指示灯外扩一圈后消失（600ms），不是常亮闪烁。
- **窗口倒计时**：15 分钟栅格画成 15 格刻度尺，当前分钟格填充，秒级推进；最后 12 秒变琥珀。
- **瀑布换挡**：命中节点的档位边框和左侧色条变绿，并在档位下写出 `▲ 节点名`；换挡时边框颜色过渡 240ms。
- **纸带**：新事件行底色闪一次再褪去（900ms）；暂停跟随时不自动滚动。
- **燃烧计**：本页打开以来的累计花费（Σ）按秒累加。
- `prefers-reduced-motion` 下全部关闭，只保留文字变化。

## 4. 组件与交互

| 区块 | 数据来源 | 设计要点 |
|---|---|---|
| 顶栏仪表带 | `GET /overview`、`POST /reconcile` | ¥/hr 与 CU/hr 分格；AutoDL 可用余额旁拆出 `(assets − blocked) ÷ 1000` 的毫元算式与代金券；Colab CU 余额 ÷ 速率得出续航小时；显存总量；tailnet 在线数；“官方通道盾牌”写明 `colab-cli · 15m 栅格 · ≥12s 间隔` 与熔断器状态（闭合 / 跳闸 + 原因）；实时 / 模拟切换与“立即协调”按钮放在最右，结果写入纸带并短暂提示 |
| 01 槽位瀑布 | `GET/PUT /slots`、`GET /pools/stock`、`GET /nodes` | 按 `priority` 从高到低排列，墨底 `P100` 标出优先级，`RSV` 标出 `reserve_colab_quota`；猎手面板用一排方格画出 Colab 并发名额（实心=占用、琥珀虚框=预留）。每个槽位一行：角色、目标 n/已分配、状态灯；回退链画成串联的“档位”，每档下方注明最近一次探测结果（Colab 503 + 耗时）或 AutoDL 该区库存与价格上限；当前命中档有指针。编辑抽屉可改目标数、增删候选、上下移动顺序、改价格上限，保存走 `PUT /slots` |
| 02 Colab 猎手 | `overview.colab`、`pools/stock.colab_probes`、事件流、Colab 节点的 `keepalive` | 窗口倒计时刻度尺 + 窗口序号；探测日志逐行显示 `colab new` 的结果（503 超时延迟、412 熔断、`[?]` 孤儿会话警告）；每个 Colab 节点两条保活通道（`ls` 3m / `exec` 15m）各一根到期进度条和心跳灯。保活区标出白名单 `sessions · ls · exec`，“没有 stop 权限”放在悬停提示里 |
| 04 AutoDL 库存雷达 | `GET /pools/stock` | 行 = 型号，列 = 区域；格内写 `空闲/总数`，底色深浅按空闲比例，0 空闲画斜线；每行同时写出展示名 `gpu_name_set`（如 RTX 4090）与规格号 `gpu_spec_uuid`（如 v-48g，前面一个箭头）；“库存用前者、开通用后者”的规则放在表头悬停提示。开通抽屉里填了展示名会立即变红提示。点任一格打开开通抽屉 |
| 开通抽屉 | `POST /nodes/provision`、`POST /tailscale/bootstrap-preview` | 预填区域与规格号；价格上限同时显示元与毫元；镜像为预设 + 自由输入（契约没有镜像列表接口）；Tailscale 标签、SOCKS5 / HTTP 端口；右半屏实时预览引导脚本（Shell / Colab Python 两页），预览接口只回占位 AuthKey |
| 03 节点名册 | `GET /nodes`、`GET /tailscale/devices` | 可排序密表：灯、名称、铭牌、槽位/角色、GPU×数量、显存、区域、单价、保活、tailnet IP、生命周期步骤、运行时长。点行打开右侧检视器 |
| 节点检视器 | `POST /nodes/{id}/action` | Tailscale 面板（100.x IP、主机名、userspace 模式、DERP 中继、在线灯、设备标签）；接入命令一键复制（AutoDL `ssh_command`、root 密码按住显示、`colab exec`、经 tailnet 的 ssh 与容器内 SOCKS5 代理）；动作按钮按状态启用；**AutoDL 安全释放步进器** `running → power_off → shutting_down → shutdown → releasing → released`；下方一条带锁的红色虚线代表“直接 release”，到达 shutdown 后锁打开、线变绿色实线，规则写在悬停提示里 |
| 登录 / 原位续期 | `GET /auth/session`、`POST /auth/send-code`、`POST /auth/verify-code`、`POST /auth/logout` | 首次未登录：网格底上的一块居中铭牌，邮箱 → 发码（60s 冷却读秒）→ 6 格验证码，输满 6 位自动提交；后端返回 `demo_code` 时出现琥珀虚线框，一点即填。会话过期（`/auth/session` 或任一接口 401 且 `session_expired`）：只叠加半透明灰化遮罩和一块琥珀顶线的续期铭牌，预填 `expired_email`；底下的工作区、打开的抽屉和未保存草稿都不卸载，续期成功后重新拉取并重连 SSE |
| 凭据与登录抽屉 | `GET /providers/auth`、`POST /providers/colab/auth/start`、`…/complete`、`PUT /providers/credentials` | Colab OAuth 画成 1→2→3 三格步骤：生成链接并打开 Google 授权页 → 粘贴 authorization code 提交 → 显示刷新后的 CU 余额；AutoDL Token、Tailscale OAuth 用密码框轮换，提交瞬间清空，不回显。Colab 授权过期时，顶栏下方和猎手面板顶部各出现一条琥珀告警条与“重新授权 Colab” |
| Agent API Keys（凭据抽屉内，SESSION 之后） | `GET/POST /auth/keys`、`DELETE /auth/keys/{id}`、`/agent-guide`、`/openapi.json` | 打开抽屉时拉取名册；签发表单 = 名称 + `FULL / READ` 分段钮 + `永久 / 30 天 / 90 天` 分段钮。签发成功后出现一块琥珀左粗边的“仅显示一次”框，三行可选中、可复制：裸 Token、`curl -H 'Authorization: Bearer …' <origin>/api/v1/overview`、`GPUFLEET_URL=<origin> GPUFLEET_API_KEY=… gpufleet api overview`（origin 运行时取 `location.origin`）。名册每把 Key 两行：名称 + 作用域徽标（`FULL` 墨底实心、`READ` 描边，不借用状态色）+ 来源徽标（`ENV` 虚线框）+ 右侧动作；第二行前缀、到期（`∞` / 剩余时长，过期则名称加删除线）、最近使用、签发人。`managed` 吊销两段式：第一次点变成实心红“确认吊销”，4 秒内再点才执行；`env` 只显示虚线“只读”，原因放悬停提示。接口 404（旧后端）/ 403（read 作用域）/ 401 时只在本区块显示一行 `/auth/keys 不支持 / 需要 full / 需登录`，不影响其他凭据卡片。底部 DISCOVERY 两个链接 + 复制绝对地址 |
| 顶栏账户格 | `/auth/session` | 邮箱 + 剩余时长；剩余不足 10 分钟时灯变琥珀并慢呼吸，出现“续期”按钮，可主动原位续期 |
| 05 事件纸带 | `GET /events/recent` + `EventSource('/api/v1/events')` 的 `fleet_event` | 过滤：全部 / colab / autodl / tailscale / 警告与错误；跟随 / 暂停；等宽一行一事件：时间、灯、铭牌、kind、消息、detail；按 `id` 去重，最多保留 500 条 |

### 4.1 三种模式，标识不混

1. **实时**：后端 `/api/v1/health` 可达且 `demo_mode=false`，顶栏写 `LIVE` 绿灯。
2. **后端演示**：后端可达但 `demo_mode=true`（`gpufleet serve --demo`），顶栏写 `LIVE · 后端演示`，琥珀灯。
3. **本地模拟**：URL 带 `?demo=1`，同样模拟登录（初始已登录，会话 47 分钟后到期，发码返回 `demo_code`），横幅里可注入熔断、会话失联、Colab 授权过期、登录过期；或后端不可达时自动降级；顶栏和横幅都有警示斜纹，横幅写明原因。模拟器在浏览器内实现同一套接口：改槽位会生效、开通的节点会经历 starting → running、安全释放会一步步推进、协调会产生事件。模拟模式下不发任何 `/api` 请求，也不开 `EventSource`。

### 4.2 安全与风控在界面上的体现

- 所有实时请求带 `credentials: "include"`，`EventSource` 带 `withCredentials`；会话 Cookie 是 HttpOnly，前端不读也不存。
- 不显示、不存储任何真实 AuthKey、Token、OAuth Secret；引导脚本预览里的 AuthKey 永远是占位符。
- 唯一例外是刚签发的 Agent API Key 明文：只存在于 AGENT API KEYS 区块组件的内存 state 里，抽屉关闭时组件卸载即清空，点“已保存 ✕”也可提前清空；不写 `localStorage`，模拟器事件流只记名称与前缀。
- 释放只暴露 `safe_release`，界面上没有“直接 release”的可用按钮。
- 熔断跳闸时，猎手面板与盾牌同时变红并写出原因，探测日志停止；界面不提供“绕过熔断”的操作。
- 示例数据里的 IP 只用 tailnet 的 `100.x` 段，不出现私网段或真实中继地址。

## 5. 来源说明

- 冻结契约：`docs/architecture-and-api.md`、`docs/autodl-api.md`。
- 登录、续期、凭据重连与槽位 `priority` / `reserve_colab_quota` 最初来自编排器转来的后端增量说明（handoff `msg_f6efc346a0dc`），现已写进 `architecture-and-api.md` 的 2.11、2.12 节。
- 2026-12-06 用 `gpufleet serve --demo --require-auth` 真实后端完整走过一遍：验证码登录（含输错）、退出、协调、改槽位、引导脚本预览、开通、安全释放、保活 ping、凭据抽屉、SSE 事件流，控制台除输错验证码那次 401 外无错误。

## 6. 工程

- Vite + React 19 + TypeScript，只依赖 `react` 与 `react-dom`；样式集中在 `web/src/styles.css`；可视化全部手写 DOM / SVG。
- `web/src/api/` 定义一个 `FleetApi` 接口，`live.ts`（fetch + EventSource）和 `sim.ts`（内存状态机）各实现一份，界面只认接口。
- 开发时 Vite 把 `/api` 代理到 `http://127.0.0.1:8090`；`npm run build` 先做类型检查再打包。
- 节点 ID 含冒号（如 `colab:hub-xq-l4-2`），拼路径时一律 `encodeURIComponent`。

## 7. 契约缺口（前端已按“可选”处理，供后端评估）

- `Node` 没有 `root_password` 字段：检视器只在字段存在时显示“按住显示”。
- 没有镜像列表接口：开通抽屉用预设 + 自由输入。
- `POST /nodes/provision` 没有代理端口字段：端口只影响预览脚本，开通时使用后端默认的 1055 / 1056。
- 库存响应不含价格：价格上限只来自槽位配置和用户输入，界面不编造实时价格。
- `/auth/session` 没有“自动续期”状态字段：界面只按 `expires_at` 显示剩余时长，不足 10 分钟时提供手动原位续期。
- 实时模式下会话过期时，浏览器会为那次 401 请求自己在控制台记一条资源加载错误，前端无法屏蔽。
- 事件 `kind` 没有词表（契约只举了 `keepalive_ok`）：探测日志按 kind 前缀和消息内容（`colab new`、`[?]`、`circuit breaker`）双重匹配。
- 槽位 `state` 只举了 `hunting`：界面用 `assigned_node_ids.length >= target_count` 判断是否满足，`state` 只作文字显示。
- Go 的空切片会序列化成 `null`（实测槽位未分配节点时 `assigned_node_ids: null`）：后端已在 2026-12-06 收口规范，所有列表字段空态均保证返回 `[]`；前端仍在入口保留容错兜底与面板故障隔离，双端防御。
- 没有“复位熔断器”接口：实时模式下只显示状态与原因；本地模拟提供注入 / 复位按钮仅用于演示。
