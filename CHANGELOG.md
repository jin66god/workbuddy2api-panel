## v1.33.0-beta.2

### 新增

- **国内版限免模型耗尽积分授权兜底**（`pool.free_quota_credit_fallback`，默认 `false`，环境变量 `WB2A_FREE_QUOTA_CREDIT_FALLBACK`，保存即热生效）：面板「配置 → 账号池与流量治理 → 选号权重 → 限流时尝试使用积分」开启后，国内版限免模型（如 `cn:deepseek-v4.1-flash`）全池免费额度耗尽、且池内已无健康免费号时，自动对满足「积分保底」的国内版账号调用官方 `POST /v2/chat/rate-limit/progress` 与 `POST /v2/chat/rate-limit/authorize` 授权改用积分续用，并原位重试当前请求；授权周期内锁定收费层与积分保底，至上游 `reset_at` 自动切回免费。池内仍有健康免费号时不会触发。
- **6023（`CraftRateMergedLimit`）按模型限额识别**：与 6003/6004/6007/6008 同属非瞬时按模型限免/额度上限，纳入按模型冷却；支持解析 5.14.x 错误体里的结构化 `reset_at` / `resetAt` / `quota.reset_at`（秒与毫秒）作为重置时刻。
- **限免授权错误体信号解析**：识别 `LIMIT_AUTHORIZE`、`actions: authorizeContinue`、`quota.status`（`pending_auth` / `exhausted` / `authorized` / `normal`），明确不可授权时写短期负缓存，避免反复空刷官方接口。

### 修复

- **旧状态恢复测试改用动态未来冷却截止时刻**：`TestLoadLegacyStateFile` 原先把冷却截止写死在 2027-01-01，过期后断言失败；改为动态未来 24 小时，消除时间依赖。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:1.33.0-beta.2`

## v1.33.0-beta.1

### 新增

- **国内 5.3.8 老客户端形态开关**（`upstream.cn_legacy`，默认 `false`，重启生效）：开启后国内账号出站改用 5.3.8 客户端形态——版本号 5.3.8、UA 单段 `WorkBuddy/5.3.8`、`x-stainless-package-version` 6.25.0、不发 `X-Device-Token` 与 5.13.x 新增头（`X-Client-*`、`X-Agent-Type`、`X-Agent-Core`、`X-Feature-Module`、`X-Agent-Runtime`）、请求体不注入 `prompt_cache_key` 与 `extra_vars`（harnessMetadata），签到族 UA 回落 axios；登录站点版本/UA 同步切 5.3.8，桌面端上报三元组取 5.3.8 安装包（commit e9991e2b…）。国际版不受影响。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:beta-cn-5.3.8`

## v1.32.1

### 修复

- **配置页「设备令牌最大有效期」表单项样式对齐**：改用与相邻配置项一致的 `grid2` + `fld` 结构（此前用无样式 `.row` 容器，标签缺少统一字号/间距与提示样式），保存与热生效逻辑不变。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.32.0

### 修复

- **短窗连续多号 12153 止损熔断门**：同一域 60 秒内出现 2 个不同且原先未禁用的账号返回 12153 会话吊销时，暂停该域派发 2 分钟（`session_dead_circuit_open` + `Retry-After`），熔断期内新请求不再发起任何服务端请求，避免换号轮转与客户端重试把整池健康号逐个送掉；熔断期内新命中不续期，同域任意账号请求成功（含单号测活）即提前解除；已禁用号复测再回 12153 不计入。已禁用号、单号 12153 均不触发。
- **设备令牌文件兼容 JSON 形态**：`upstream.device_token_file` 单文件与按号目录现同时接受纯文本 `v3:...` 与 `{"token":"v3:..."}` JSON，不再把整段 JSON 当令牌发送。
- **已知企业 / iOA 账号不发送 X-Device-Token**（与官方客户端口径一致）。
- **多行错误压单行**：服务端 HTML 错误页的换行、制表符与连续空白折叠为单个空格后再截断，运行日志不再被拆成多条错乱片段。
- **批量测活串行错峰与随机探活句**：全部/批量测活并发由 2 改为 1，账号之间按通用账号间隔 + 抖动错开；探活词改为从简短日常问候中随机挑选。
- **后台定时任务每轮随机打乱账号执行顺序**：签到、活跃上报、保活、旅行、夜猫子、余额刷新与测活批次不再固定按账号池顺序请求。

### 新增

- **设备令牌超期硬作废**（`upstream.device_token_max_age`，默认 `"0"` 关闭，支持环境变量 `WB2A_DEVICE_TOKEN_MAX_AGE`，热生效）：设为大于 0 的时长（如 `"5m"`）后，`v3:` 令牌外层明文签发时刻（零解密读取前 9 字节）或文件 mtime / 推送更新时间超过该值即停发 `X-Device-Token`（宁缺毋滥，不回落更旧来源）；面板配置页高级设置区同步入口。
- **保活专用账号间大间隔**（`schedule.keepalive_account_delay`，默认 `"0"` 沿用通用账号间隔，热生效）：设为 `3m`–`5m` 时保活账号之间按该间隔 + 随机抖动错开续期，并脱离整点槽位异步执行、不阻塞后续定时任务（同一时刻仅允许一轮保活）；面板「配置 → 定时任务 → Token 保活」同步入口。
- **请求记录保留失败根因**：`request-logs` 每条记录新增 `error` 字段，写入末端错误（传输层错误 / 空正文服务端错误 / 服务端原文，截断单行），便于直接在面板定位 401/12153 等失败原因。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.31.0

### 修复

- **账号表模型冷却提示不再撑破状态列**：`.rate-limits` 去掉写死的 210px 最小宽度，改为 150–176px 区间并允许框内换行，单元格统一 `overflow-wrap:anywhere`；窄屏下用量块与操作列可换行、列内边距收紧——1280 视口起账号表不再横向溢出、把右侧操作列挤出视口（宽屏仍保持原单行排版）。
- **X-Device-Token 注入补齐**：`/v3/config` 目录探测与桌面端报告 / 外观 / 专家列表 / 专家对话等手工拼头请求补注入 `X-Device-Token`（此前只有走公共头族的请求才带）。
- **按号推送过期不再静默回退**：启用过按号推送后，条目全部过期或被单号清除不会回退到全局推送 / 静态令牌（避免多号突然共用同一设备令牌）；`DELETE /panel/api/device_token?all=1` 清空全部推送可退出按号模式。状态新增 `last_push_at` / `earliest_push_expiry` / `note`，按号状态带 `updated_at` / `expires_at`。
- **外部供给脚本与文档**：`generate.cjs` 参数解析支持 `--api-key` / `--timeout-ms`，兼容没有 `index.cjs` 的 SDK 目录（`build/Release/turing_sdk.node`），新增 `--help` 与 `WB_TURING_CHANNEL/PRODUCT/VERSION` 环境变量；README 补 wineserver 管道阻塞与登录链路说明。

### 新增

- **`auto:` 自动选域前缀（`auto_realm.enabled`，默认关闭）**：某域生效倍率为 0（免费）而另一域非 0 时优先使用免费域；其余情况（倍率相等、两边都非 0 或两边都免费）不区分 cn/global，按既有池选号逻辑合并选号（会话粘性、快过期积分优先、成本分层）。新会话落免费域、老会话已有绑定保留；选中账号所在域即出站域，记账倍率与 effort 映射按实际账号域计算。`/v1/capacity?model=auto:<模型>` 额外返回 `auto_realm`（首选免费域，或合并模式时 `merged`）/ `auto_mode`（`free` / `merged`）/ `auto_accounts`。开启方式：在配置文件中设 `auto_realm.enabled: true`（需重启）；`auto:` 为请求级模型名前缀，不进入 `/v1/models` 列表（模型目录中若本身存在名为 `auto` 的模型，对应写法为 `auto:auto`）。注意 `auto:` 不保证会话粘性与前缀缓存连续性：同一会话优先复用已绑定号，绑定号不可用时换号可能跨域，跨域换号会导致前缀缓存重算。
- **合并池调度策略可配**：`pool.strategy.merged`（默认 `weighted_random`，可设 `round_robin` / `sequential_exhaust`），`auto:` 合并模式与未指定域的选号按它执行；面板配置页、README 同步。
- **设备令牌长度上限可配**：`upstream.device_token_max_len`（默认 65536，可调 1024–131072，环境变量 `WB2A_DEVICE_TOKEN_MAX_LEN`）；文件 / 目录 / 推送 / 登录链路统一按该上限校验，面板配置页同步入口。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.30.5

### 修复

- **重新登录后的旧凭证防误杀**：同一账号重新登录替换凭证时，旧凭证对象立即标记退役——禁止再刷新、写盘或采纳磁盘上的新会话令牌；12153/网关 401 的连续计数、禁用与失效标记均按当前凭证对象指针校验，旧在途请求的失败不再把刚重登的新会话再次打入冷却或禁用；重登成功同步清零遗留的 12153 计数并落盘。
- **同账号并发网关 401 合并窗**：同一账号多条在途请求同时收到网关 401 时，5 秒窗口内只让首个请求进入 refresh 求证与 session dead 计数，其余按同一次事件跳过（不刷新、不罚号，仍按失败换号），避免瞬间打满连续 3 次阈值误杀健康账号；跨窗口的独立失败仍照常累计。
- **网关 401 与刷新失败保护**：401 请求已携带被并发刷新后的新令牌时直接原位重发；刚刷新签发的令牌仍 401 时进入 60 秒防抖，不再反复轮换一次性 refresh token；凭证已退役的旧请求不再触发刷新、冷却或计死。
- **显式 `prompt_cache_key` 按账号隔离**：客户端显式携带的缓存键在换号时按 `(账号, 原值)` 稳定改写为该账号专属值（同账号内多轮/重试/降级保持一致），不再跨账号复用同一缓存键；未携带时行为不变。
- **设备令牌上限与缓存**：设备令牌上限提高到 64KB（真机 5.13.2 实测约 28–38KB；此前 1KB/4KB 会拒绝真实令牌），并校验仅单行可见 ASCII；推送请求体上限 128KiB；外部文件热读缓存改为 5 秒。

### 新增

- **外部设备令牌（X-Device-Token）完整供给链**：支持单文件或按号目录 `<dir>/<uid>.txt`（目录模式缺号严格不回退，登录阶段读 `default.txt`）、面板内存推送 API 与脱敏状态；解析优先级为按号推送 > 文件/目录 > 全局推送 > 账号凭证 > 静态配置。新增 `upstream.device_token_intl`（默认 false，仅 CN 发送）。配置保存即热生效并立即清文件缓存。
- **设备令牌登录写入**：面板登录与命令行 `login.sh` 在 `auth/state`、`auth/token`、`login/account` 三步都注入外部设备令牌，并把解析到的令牌随凭证写入 `device_token` 字段；已有账号重新登录且未配置外部实时源时保留原值。
- **设备令牌面板入口**：配置页高级设置区新增设备令牌文件/目录输入、国际版开关与状态行（来源/前缀/长度/更新时间，脱敏），支持刷新状态；新增 `GET/PUT/DELETE /panel/api/device_token`、`POST /panel/api/device_token/refresh`、`GET/PUT/DELETE /panel/api/accounts/{uid}/device_token`。提供外部供给脚本 `scripts/device-token/generate.cjs` 与说明。
- **刷新令牌短指纹日志**：刷新令牌轮换与 12153 吊销日志输出 12 位 SHA-256 指纹（`rt_fp`），不暴露令牌原文，便于排查同一 refresh token 的轮换与多端挤兑链路。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.30.4

### 修复

- **会话头族按账号隔离**：换号重试时不再把上一个账号的 `X-Conversation-ID` / `X-Conversation-Request-ID` / `X-Root-Request-ID` / `X-Trace-ID` 带给新账号——会话 ID、轮次 ID（根请求 ID 与轮次 ID 同值）与 trace 均按 `(账号, 原值)` 稳定派生（会话 ID 为带连字符 UUIDv7，轮次与 trace 为 32 位 hex），同账号内多轮、重试、降级保持原值，换到别的账号即为该号独立 ID；`baggage` 与 `extra_vars` 的上下文窗口 ID 随之跟随。对话与联网搜索两条链路同时生效。
- **刷新后仍 401 的防抖**：刷新拿到新 access token 后原位重发仍返回非 12153 的网关 401 时，对同一组 `(accessToken, refreshToken)` 记 60 秒窗口，窗口内不再触发按需刷新（此前每个请求都会再刷一次，把一次性 refresh token 连续轮换掉）。
- **并发空窗不再二次轮换令牌**：401 回来时若账号令牌已被别的并发请求换新（本次请求用的是旧令牌），改为不刷新、直接用新令牌原位重发一次；已持刚刷新签发的令牌仍撞 401 的请求直接进入防抖窗口，不再刷新。重新登录换入新令牌或再次刷新成功后窗口自动失效。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.30.3

### 修复

- **对话请求兼容**：11153（工具结果后直接跟 user）补空 assistant 同号重试一次，不罚号、不占轮转槽位；工具结果前插入的 system/developer 后移，避免 assistant → system → tool 被判 11148；流式工具调用首片无 name 时，后到的 name 保留不再被当重复分片删掉；`messages[].content` 为 `null`、缺字段或空数组 `[]` 时统一补为空串。
- **流式收尾**：上游未给 `finish_reason` 也未发 `[DONE]` 就结束时，改补 `upstream_stream_interrupted` error 帧，不再伪装成 `finish_reason=length`；该校验帧不对账号计罚。
- **模型目录**：CN 目录首号失败顺延下一个号（最多 3 个）；拉取失败沿用上次成功快照，`/v1/models` 与面板模型页同口径。
- **刷新凭证护栏**：12153 按文案二分——`invalid_grant` / `revoked` 才算会话失效，其余归「不确定」按 1→2→4…封顶 30 分钟退避、连续 6 次才升级；已被服务端拒绝的 refresh token 记住不再重放；刷新前先读盘采纳新凭证；成功结果按旧 RT 复用 60 秒。
- **面板安全**：非 GET/HEAD 的跨站写请求回 403（有 `Sec-Fetch-Site` 时以它为准，反代改写 Host 不误拦同源）；面板 API 统一 `Cache-Control: no-store`。
- **出站指纹**：跟版 CN 5.13.2 / GL 5.13.4（CLI 2.185.0）；chat UA 两版统一 `WorkBuddy/<ver> WorkBuddy/<ver> CLI/2.185.0`（品牌 slug 只保留在 RPC 族）；补 `X-Agent-Core` / `X-Feature-Module`、`baggage` 扩为 8 成员、RPC 全链路带 `X-Device-Token`；global 模型目录探测的桌面端 UA 固定为 CN 形态。
- **chat 请求体**：缺省补 `cache_retention` / `reasoning_summary` / `extra_vars`（已有不覆盖）。
- **缓存重算告警归因**：`cache miss` 日志带账号、会话哈希、原因（ttl / switch / same / nohist / nosess）、间隔与上次账号；服务端错误 body 日志放宽到 1KB。
- **面板配置与文案**：「配置 → 排程 → Token 保活」新增「按 token 年龄续期（小时，0 = 关闭）」输入框，保存热生效。

### 新增

- **按 token 年龄续期**（`schedule.keepalive_aged_hours`，默认 0 关闭）：开启后保活会对 AT 签发已满该小时数、或 refresh token 距到期不足 10 天的账号续期；按年龄续期之间至少间隔 5 分钟错峰。
- **refresh token 到期记录**：解析并保存 `refreshExpiresAt`（或由 `refreshExpiresIn` 推算），用于提前续期判断。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`

## v1.30.0

### 新增

- **定时测活**（`schedule.liveness_enabled` 默认开、`schedule.liveness_minutes` 默认 30 分钟）：每隔一段时间检查一遍
  「整个号在限流冷却、熔断或连败降权中」的账号，逐个发一条最短的真实对话（`max_tokens=16`），测通就提前恢复；
  余额不足、只是某模型限额、禁用与暂停选号的账号不测。会真实走 chat 链路并可能扣一点积分，可在配置页关闭或调整间隔。
- **面板单号测活 / 全部测活**：账号行新增「测活」按钮（立即测一次并回显结果与上游回复），工具栏新增「全部测活」按钮
  （后台并发跑，结果看各号「上次测活」与运行日志）；「上次测活」记录时间、成功与否、模型、耗时、扣费与是否恢复了账号，
  写入 `state.json` 重启不丢。模板默认 30 分钟一次，配置页「定时测活」「测活间隔（分钟）」热生效。

### 修复

- **上游偶发孤立的 DSML 工具调用闭合标记**：长上下文或思维链切分时，上游偶尔只吐出无配对开始标签的
  `invoke>` / `calls>` / `parameter>` 闭合标记，此前会原样透给客户端、污染对话历史，且无工具调用时让客户端回合空转。
  现在块外遇到完整的孤立闭合标记一律剥离并计入观测（含正常正文时静默剥离并记 WARN）；剥离后既无可见正文也无
  tool_calls 时，流式在流尾改发 `upstream_parse` 错误帧、非流式返回 502，请求记录记 `stream_error` / `http_error`，
  不冷却账号、不扣罚。

## v1.29.0

### 修复

- **刷新凭证即刷即存**：`/v2/plugin/auth/token/refresh` 拿到新 accessToken / refreshToken 后立即写回内存并原子落盘，
  不再依赖调用方随后 `SaveAtomicRetry`；消除「刷新成功到写盘之间进程退出或写盘失败 → 磁盘仍是旧 RT →
  重启后重放旧 RT 被上游 `12153` 吊销整条凭证链」的窗口。
- **异常响应也保存已轮换的 refreshToken**：刷新响应缺新 accessToken 或 accessToken 未变化、但上游已下发新 refreshToken 时，
  同样写回并落盘新 RT，避免旧 RT 重放触发 12153。
- **磁盘凭证采纳加到期时间单调守卫**：刷新失败采纳磁盘凭证时，磁盘到期时间早于内存的旧凭证不采纳，防止内存倒退回旧 RT。
- **国内登录请求对齐官方桌面端**：`auth/state`、`auth/token`、`login/account` 改走 `https://www.workbuddy.cn`；
  登录请求补 `X-Requested-With: XMLHttpRequest`，`auth/state` 补设备画像头 `X-Device-Id` / `X-Channel-Device-Id`
  （同一 UUIDv4）与 `X-Device-Name`；国内三端点超时分别为 8s / 4s / 4s；取账号遇 `12151` 最多重试 5 次（间隔 1s）。
- **添加账号默认登录站点改为国内（workbuddy.cn）**：登录站点顺序调整为 国内（workbuddy.cn）→ 国内（codebuddy.cn）→
  国际（workbuddy.ai），默认选中 workbuddy.cn。国内仍是两个入口。

### 新增

- **任务时间打散参数**（`schedule`）：`task_slot_jitter`（默认 5m，整点任务启动随机延迟上限）、
  `task_kind_stagger`（默认 10s，同槽多类任务按序错峰间隔）、`task_account_delay` + `task_account_jitter`
  （默认 2s + 3s，签到 / Token 保活等任务账号间固定间隔 + 随机附加）；支持热更新，非法或负值配置报错。

## v1.28.21（2026-12-19）

### 修复

- **国际版单号签到恢复**：国际版签到活动已于 2026-12-16 开放（每日 25 积分）；删除面板
  单号签到的 `IsGlobal` 提前拒绝，国际版与国内版走同一条 `DailyCheckin` 链路。自动排程
  仍保持「先查活动状态，仅 active 且未签才签」；额度耗尽提示同步去掉「国际版只能充值」
  的过时文案，改为两域均可经下次签到回血或充值。
- **11133 偶发同号重试一次**：模型供应商拒绝参数（11133 `model_param_invalid`）线上会偶发，
  首次被拒后等待片刻用**同一账号**重放一次（保留账号级前缀缓存，不消耗换号槽位、不换号、
  不罚号）；仍被拒才按原样 400 透传。

### 面板

- **用量单位可切换**：账号池工具栏与用量页「总 token」卡片可切换英文缩写（k/m/b，默认）
  与中文数量级（万/亿/万亿/亿亿），仅影响显示。
- **在途列显示「已用 / 上限」**：`/status` 透出按域的在途上限（`in_flight_max`），账号表
  在途列显示已用/上限，触顶时上限标红并提示暂不参与选号。
- **吐字速率时序图**：用量页新增每桶平均吐字速率（tok/s）折线图，无观测处断线，带峰值
  与均值参考线。
- **提示文案**：prompt / completion 指标与悬停提示补充「输入 / 输出」中文括注；顶栏新增
  GitHub 仓库入口。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`（linux/amd64、linux/arm64），tag `v1.28.21`。

## v1.28.20（2026-12-17）

### 修复

- **积分余额不再把资源点包算进积分池**：余额快照与逐包明细按 `CapacityUnit` 只统计积分包
  （`credits` / `credit` / 空），资源点包（`point`，如 Buddy AI 体验版 15000 点）不再计入
  积分余额、到期桶与包数；`cmd/credit` 同步过滤。
- **流式异常终态记失败**：流以 `finish_reason=abort/aborted/error/network_error` 收尾时
  日志归 `stream_error`（客户端已断开则 `interrupted`），并保留 `finish_reason` 字段；HTTP 200
  与已透传 SSE 不变。
- **裸 HTTP 500 不再罚号**：响应体无业务码的 500 只换号不记失败；带业务码的 500 仍按服务端
  故障计罚。401 错误文案带上 `WWW-Authenticate` 摘要，便于区分网关拦截与凭证失效。
- **Responses usage 的 null 不再伪造 0**：`cached_tokens` / `reasoning_tokens` / 顶层计数为
  null、缺失、负数或非数字时按「未观测」处理，不补 0；`output_tokens_details.reasoning_tokens`
  保留规范缺省 0。
- **出站请求体清理**：聊天请求剔除 `store` / `prompt_cache_retention` 两个服务端不认的提示字段。
- **面板主题可回到「跟随系统」**：主题按钮改为 跟随系统→浅色→深色→跟随系统，系统深浅色切换
  改经 `MediaQueryList` 监听。
- **配置页时长校验接受裸 `"0"`**：`time.ParseDuration` 合法值 `0` 不再被标红拦保存。

### 新增

- **本机页面跨域读取（仅本地来源）**：`localhost/127.0.0.1/::1` 与（启用 API Key 后的）
  `null` / `file://` / `app://` 来源可带 CORS 头；`/panel/` 不回跨域头，预检 `204`，
  Allow-Headers 含 `Anthropic-Version`、`Anthropic-Beta`、`anthropic-dangerous-direct-browser-access`。
- **`/v1/models` 支持 Anthropic `models.list` 形状**：带 `anthropic-version` 头或 `?beta` 时返回
  `type/id/display_name/created_at` + `has_more/first_id/last_id`；其余请求仍是 OpenAI `object:list`。
- **出站指纹跟版**：CN 5.13.1 / 内置 CLI 2.185.0，GL 5.12.5 / CLI 2.181.0；`/v3/config`
  两域改 RPC 三段 UA 并带 `X-Requested-With: XMLHttpRequest`；签到族
  （`daily-checkin` / `checkin-activity-status`）改 Electron 全串 UA（CN `WorkBuddy/<ver>`，
  GL `WorkBuddyAI/<ver> workbuddy-ai/<ver>`）；`/v2/report` 三元组（commit/releaseDate）两域同步新包。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`（linux/amd64、linux/arm64），tag `v1.28.20`。

## v1.28.19（2026-12-13）

### 新增

- **面板添加账号新增「国内（codebuddy.cn）」登录站点**：与国内 workbuddy.cn、国际
  workbuddy.ai 三个入口并存，单选一行排列，codebuddy.cn 默认选中。
- 该站点设备授权走 `https://www.codebuddy.cn/v2/plugin/auth/{state,token}` 与
  `/v2/plugin/login/account`，`platform=CLI`、UA/version `2.63.2`，签出 token 的
  `iss`/`domain` 为 `www.codebuddy.cn`（与存量 CodeBuddy 号同类）。
- 登录落盘时 `domain` 缺省回落站点域名，避免 codebuddy.cn 凭证被按 realm 误判到
  workbuddy 主机。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`（linux/amd64、linux/arm64），tag `v1.28.19`。

## v1.28.18（2026-12-10）

### 修复

- **重登后仍显示「已失效·需重登」**：热加载 / 导入走的是 `upsertLocked`，此前只替换凭证、
  不清状态标记，重登成功了面板还挂着失效标签。现在按「凭证明细确实变化」判定重新授权，
  清掉 `auth_rejected` / `renew_dead` / 连续失效计数；定时 `SyncToDir` 换的是同一份凭证，
  不会误清。
- **人工复活 / 解冻不会留下失效标记**：`ReviveDisabled` 与 `Revive` 一并清 `auth_rejected` /
  `renew_dead`，否则解冻后仍被 `unusable()` 拦住、候选里永远选不到。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`（linux/amd64、linux/arm64），tag `v1.28.18`。

## v1.28.17（2026-12-10）

### 修复

- **凭证状态重新定义：把「还能用」和「已经不能用」分开**。`renew_dead`（refresh 返 12153
  且 AT 未被上游拒 → 仍可服务、到期即死，仍参与选号）与 `auth_rejected`（401
  `invalid_token` / `session expired` / `12153` 且本次请求已被拒 → 完全不可用，立即退出
  选号、保留凭证等重登）严格区分，两者互斥。
- **死号不再被「本地 AT 未过期」永久豁免**：余额刷新拿到 `token_rejected`、刷新又失败时，
  不再拿本地 `expiresAt` 判定「AT 仍有效」而跳过计死——那一刻 AT 已被上游 401 拒掉。
  此前这类号留在池里每 5 分钟空刷一次 401，面板还显示健康。
- **任务链与手动查询的 401 立即可见**：猫猫旅行 `buddy-info` / `status`、面板手动单号
  「查询」、chat 明确判词、balance 401 四处接线到 `auth_rejected`，不再等 3 次阈值。
- **成长中心族改官网网页形状**：猫猫旅行、成长任务、连登、抽奖、热力图、补签卡、
  积分补偿改用网页域 + `X-Client-Platform: web` + Chrome UA + `Sec-CH-UA*` / `Sec-Fetch-*`
  + `Referer`，只靠 session Cookie 认人，不再用桌面后台服务的 `Bearer` / `X-User-Id` /
  `X-Domain` 打对话域。
- **网页登录态失败不再整条链报错**：取不到一次性登录码时降级为无 Cookie 直发一次。
- **网页域按凭证签发方选**：`domain` 含 `codebuddy.cn` 的老号不再打 `workbuddy.cn`。
- **旅行领奖改发空对象 `{}`**：网页端按当前在途记录领奖，不吃 `record_id`。

### 新增

- 账号状态新增 `renew_dead` / `renew_dead_at` / `auth_rejected` / `auth_rejected_at` /
  `at_expires_at` / `at_remaining_days`，全部持久化；重登换新凭证、手工复活、refresh
  成功时自动清除。
- `unusable()` 统一「不可选」判定（`disabled` / `paused` / `auth_rejected`），选号、
  healthy、模型级视图、冷却表走同一处。
- 账号池新增两个状态标签：「已失效·需重登」（红）与「不可续期·剩 N 天」（橙）。
- 新增 `GET /panel/api/identities`：只返回 `uid` 与 `rt_sha8` / `at_sha8` 指纹和实例名，
  用于两台面板 diff 同一个 refresh token 是否被多处共用。

### 镜像

- `ghcr.io/jin66god/workbuddy2api:latest`（linux/amd64、linux/arm64），tag `v1.28.17`。

## v1.28.12（2026-12-07）

### 界面

- **模型状态徽章回到「积分倍率」列**：上一版把它们挂在模型 ID 行，模型列被状态标签挤得凌乱。
  现在徽章与价格同格同行（生效价 + 划线原价 + 徽章），模型列只保留 ID、名称与能力标签；
  倍率列设了最小宽度并禁止换行，多个徽章并排也不撑高行高。
- **徽章文案统一中文**：国际版上游下发的是英文（`Free Now` / `Night Discount` / `Pro Only`），
  中文界面里一半英文很跳。现在映射为「限时免费 / 夜间折扣 / 限时折扣 / 订阅优先」，
  原文保留在悬停提示里备查。

## v1.28.11（2026-12-07）

### 修复

- **计费与签到类请求的 `X-Domain` 改为跟随请求落点**：此前优先用账号文件里的
  `www.codebuddy.cn`，而这类请求实际打到 `www.workbuddy.cn`，头与请求不在同一域；
  客户端这个头也是实际落点域。
- **小程序口径不再带桌面端的 `X-Request-ID`**：成长任务的 mp 请求从计费头族继承了这个
  头，而客户端在该链路上没有对应形态；与 `X-Client-*` 三头一并撤掉。
- **国际版版本段跟到 5.12.3 / CLI 2.181.0**：聊天 UA、`X-IDE-Version`、
  `X-Client-Version`、`/v2/report` 三元组（commit `0c00400a…`、releaseDate
  `1796361597057`）与登录站点表同批更新。两个域现在都是 5.12.3 + CLI 2.181.0。

### 界面

- **模型状态徽章重做，与面板既有标签同族**：之前「订阅优先」另用一套方角样式，和
  现有的 `high` / `low` 药丸不一致；现在全部复用同一种药丸，只新增三种语义色
  （限时免费=红、夜间折扣=青、订阅优先 / Pro Only=橙）。
- **徽章移到模型 ID 行右侧**，与客户端模型选择器一致：ID 行显示状态、名称行显示能力
  标签、倍率列只留价格（有折扣时生效价 + 划线原价）。多个徽章在同一行内自动换行，
  不挤模型名、不侵入价格列。

### 文档

- README 三处与面板 `user_agent` 提示统一到 `5.12.3` / `2.181.0`。

## v1.28.9（2026-12-07）

### 修复

- **出站请求头按真机形态重写**：去掉两条客户端从不发送的 `X-Machine-ID` / `X-Session-ID`
  （设备标识在 `/v2/report` 的请求体里）；`Origin`、`Referer`、`Accept-Language`、
  `X-Requested-With`、`X-CodeBuddy-Request` 不再出现在刷新、取目录等非聊天请求上；
  `X-Product` 恒为 `SaaS`；计费与签到类 UA 改为 `axios/1.16.1`。
- **补齐聊天链路的客户端指纹头**：`x-stainless-*` 八个、`X-Agent-Type` /
  `X-Agent-Intent` / `X-Agent-Runtime`、`X-Private-Data`、`acp-connection-id`、
  `baggage`、`traceparent`、`b3`；企业号另补 `X-Auth-Method` / `X-Id-Source` /
  `X-Userinfo`（个人号三头全不发）。会话 ID 改为真机同形的 UUIDv7，
  `X-B3-SpanId` 改为独立随机；国际版聊天 UA 首段纠正为 `WorkBuddy/`。
- **取模型目录的 UA 改为真机形态**：原用的 `CodeBuddyIDE/4.12.0 CodeBuddy/4.12.0`
  在客户端分发包里并不存在，且只返回 28 个模型；真机形态返回 69 个（缺的是
  deepseek-r1、GLM-4.6、GLM-5.0-Turbo、Kimi-K2.5 等）。
- **模型列表改为与客户端一致**：全量模型表混着内部档位别名（`auto` / `balanced-model` /
  `deep-model` / `default-1.x`）、代码补全模型（`codewise-*` / `completion-gf`）、
  实验版本（`hy4dev*` / `hy4ctrl`）与旧版模型；客户端下拉框用的是其中的 `agents`
  分组。现在只列客户端能选的（国内实测 23 个，含试用模型），被隐藏条目的能力信息
  保留，直接按 id 调用仍可用。
- **补上「订阅优先」档位徽章**：此前只解析优惠（限时免费 / 夜间折扣），没解析
  `modelTiers`；现在档位徽章与悬停说明出现在 `/v1/models` 与面板模型页（国内实测
  命中 7 个模型，全部在客户端可选集内）。
- **客户端版本段跟到 5.12.3，CLI 段跟到 2.181.0**：客户端版本、`X-IDE-Version`、
  `X-Client-Version`、`/v2/report` 三元组（commit `ecf7b820…`、releaseDate
  `1796233767233`）与登录站点的国内版本表同批更新；`CLI` 段取自分发包
  `cli/package.json`（2.181.0），此前 2.176.0 会拼出官方不存在的组合。国际版 5.11.7
  仍为 2.176.0。

### 其他

- 新增 7 份真机请求头样本与逐名比对用例：多带一个头或漏带必带头，测试直接失败。
- 新增档位 / 可见性单测与前端静态断言。

## v1.28.6（2026-12-06）

### 修复

- **面板「刷新」不再长时间停在「刷新中…」**：手动全量刷新此前复用周期任务的账号级起跑错峰
  （默认 5m × 15% = 45s），点一次要等最慢的账号错峰结束才返回。新增立即版入口，手动刷新
  不做错峰；周期任务仍按原窗口错开。
- **登录成功后同步重查官方补偿**：此前只刷新 overview，补偿卡片保留登录前的旧结果（包括
  401 失败行），看起来像「登录了还在报错」。现在登录完成会重查补偿，新号立即纳入。
- **补偿失败行只显示短判词**：上游 401 的响应体是整页 HTML，之前截 120 字会带出一大段标签；
  现在只保留「upstream token_rejected (http 401)」。

## v1.28.5（2026-12-06）

### 修复

- **添加账号二维码恢复显示，国内版长链接不再被静默隐藏**：二维码编码器此前只支持到
  QR v6（134 字节），国内版授权链接带 `loginSessionId` 后为 159 字节，生成直接失败、
  前端 catch 里隐藏二维码，表现为「国际版有二维码、国内版没有」。编码器扩到 v9
  （数据容量 230 字节），补齐 v7+ 必需的版本信息块，并把对齐图案改为先于定时图案绘制；
  国内版链接自动选 v8、国际版仍为 v6。超过 230 字节时仍按原设计降级为只显示链接。
- **登录成功后不再弹出「unknown or expired state」红色错误**：登录轮询拿到 `done` 后后端会
  删除 state，前端 3 秒一轮的在途请求晚到时收到 404，旧代码在 `catch` 里无条件把它渲染成
  红色错误，覆盖刚显示的成功提示。现在每次 poll 固定自己的 state，`done` 时先作废
  `loginState`，迟到响应一律忽略，成功提示不会再被覆盖。
- **二维码渲染尺寸修正**：`.addqr svg` 在全局 `box-sizing: border-box` 下被 8px padding
  压缩到 212px，模块落在非整数像素上会发虚；改为 `content-box`，228px 内容原样渲染。

### 其他

- 新增二维码回归测试：国内版 159 字节 → v8、国际版 110 字节 → v6、超长输入必须抛错。

## v1.28.3（2026-12-06）

### 修复

- **添加账号的授权链接改为桌面端口径，登录站点收敛为国内版 / 国际版两个**：此前
  `auth/state` 固定发 `platform=CLI`，国内版拿到的是 `copilot.tencent.com/login`
  旧 CLI 登录页，国际版也缺桌面端参数。现在国内版发 `platform=workbuddy`，返回
  `www.workbuddy.cn/login`，并补 `version=5.11.3` 与 `loginSessionId`；国际版发
  `platform=workbuddy-ai`，返回 `www.workbuddy.ai/login`，补 `version=5.11.7`。
  设备码三端点同步桌面端头族（`X-Domain` / `X-Product` / `X-Custom-Channel-Id` /
  `x-no-*`，RPC 族 UA）；`auth/token` 按真机不带 `X-Domain`，`login/account` 带 Bearer。
  登录弹窗只保留「国内版（workbuddy.cn）」「国际版（workbuddy.ai）」两项，
  旧 `site=workbuddy` 作为国际版别名继续兼容；`login.sh` / `cmd/login` 同口径。

## v1.28.2（2026-12-05）

### 修复

- **国内版积分 / 任务默认域改为 `www.workbuddy.cn`**：此前对话走 `workbuddy.cn`，
  积分、签到、成长任务却仍打旧的 `codebuddy.cn`。用 `workbuddy.cn` 签发的 access
  token 请求 `codebuddy.cn` 的 billing 端点会被 APISIX 网关直接回
  `401 Authorization Required`（HTML，无业务信封），表现为「chat 正常、签到/余额
  401、账号仍显示可用」，并连带每轮余额刷新都去试一次已失效的 refresh token、刷屏
  「refresh token 已失效但 access token 仍有效」。现在 CN 侧 billing / growth /
  activity 与对话域保持一致；需要退回旧口径时仍可用 `cn.billing_base` 显式覆盖。
  面板「CN 积分 / 任务 base」的默认值提示已同步。

## v1.28.1（2026-12-05）

### 修复

- **服务端在 200 之后断流不再记成「客户端中断」**：流式响应头已发出后服务端把连接剪断时，
  此前一律记 `interrupted`、给该账号记成功并把会话绑到它身上——失败归因失真，还会让
  后续轮次继续钉在刚断流的链路上。现在先看请求上下文：客户端确实断开才记 `interrupted`；
  客户端还在时记 502 观测并打 WARN，不记成功、不罚号、不续绑粘性。
- **工具调用流缺末帧 usage 不再记成功**：服务端把 `tool_calls` 分片发完就结束、末帧 usage
  始终没到时，客户端拿到的是半截 JSON 参数，但此前仍记 `success`，这类失败在成功率里
  完全看不见。现在按「见过工具调用分片 + 没有 usage + 客户端未显式关闭 include_usage」
  归为 `interrupted` 并留一行 WARN；状态码与已发出的字节不变。
- **面板密钥输入框回车不再整页刷新**：输入框在 `<form>` 内，原来靠内联 `onsubmit`
  拦提交，但严格 CSP 会拦掉内联处理器，回车仍触发浏览器原生提交，刚输入的密钥和面板
  已加载状态一起丢失。改为在 app.js 里监听 `submit` 并阻止默认行为。

### 可观测

- **新增认证债务快照与 `/healthz/auth` 探针**：`/healthz` 增加 `reauth_required` /
  `restricted` / `disabled` / `session_dead` / `zero_credit` / `low_credit` /
  `credit_floor`；`GET /healthz/auth` 在出现「重登能救」或「封禁」账号时返回 503，
  便于监控直接判读，不必依赖 JSON path。`session_dead` 与额度分层不计失败——这些号
  现在还能用，避免把「快用完」误报成「已死」。

## v1.28.0（2026-12-04）

### 新增

- **用量总览新增「缓存」指标卡**：显示上游前缀缓存的命中 token 总量与命中率
  （命中 /（命中 + 未命中）），紧跟「总 token」排列，因为「这几十万 prompt 里有多少是复用命中」
  必须挨着看才有意义。没有缓存观测的历史与账号显示 `—`，不用 `0%` 冒充「一次都没命中」。
  缓存 token 超过 10 亿时按 `B` 显示（原 `fmtTok` 只在 `M` 截断会写成 `5900.00M`）。
- **用量明细新增「缓存」列**（按账号 / 按模型 / 按域三张表同步）：单元格上排是命中率
  （≥90% 绿、80–90% 黄、<80% 红），下排是命中 token 绝对值，悬停可看命中/未命中明细。
  命中率脱离绝对量看不出规模，两数同格；无样本时整格 `—`。

### 变更

- **任务中心的实时任务状态移到标题栏**：原来「数据 N 秒前拉取；轮询间隔不低于后端缓存 45 秒」
  独占一整行夹在标题与任务列表之间，把「标题 → 列表」的层级切断。现在压缩成 `0 秒前更新`
  （带 6px 状态灯，成功绿 / 失败红）放在标题栏右侧的刷新控件组之前，完整口径放悬停提示。
  读取失败时该处变红显示「更新失败」，原来只是把长句子替换成错误信息、没有颜色区分。

### 界面

- 用量总览的 KPI 网格由 6 列改为 7 列，窄屏断点随之从 3 列改为 4 列（7 张卡在 3 列下会排成
  3+3+1 落单）。总 token 卡的副标题收短为 `prompt 99.6%`——7 列后单卡约 153px，
  原 `prompt x% · completion y%` 会被省略号截断，completion 占比在下一张卡里已有。

## v1.27.22（2026-12-03）

### 修复

- **全池在途占满回 429 `pool_busy`**：此前所有账号都跑到 `pool.max_in_flight` 时回
  `503 no_healthy_account`，语义上等同于「服务挂了」，下游只会盲目重试并把槽位压得更满。
  现在改回 `429` + `Retry-After: 5`，`gateway_hint` 带 `no_pick{...}` 计数；
  运行日志同时标注「全池在途占满，账号本身没有故障」，避免把并发上限问题读成账号故障。

## v1.27.21（2026-12-03）

### 修复

- **国际版出站形态跟到 5.11.7 分发包**：UA 的客户端版本段与 `X-IDE-Version` 由
  `5.9.4` 改为 `5.11.7`，内置 CLI 段由 `2.165.0` 改为 `2.176.0`（两个分发包当前内置同版）；
  桌面端 `/v2/report` 的版本三元组按国际版 5.11.7 真机上报重采
  （commit `525fde10…`、releaseDate `1795618165629`），不再盖 2026-10-30 旧包的指纹。
- **国际版不再跳过桌面端身份三头**：`X-Client-Version` / `X-Client-Platform` /
  `X-Client-Product` 改为两侧都发，产品段按 realm 分叉——国内 `WorkBuddy`、国际
  `workbuddy-ai`。旧口径建立在「国际版停在 5.9.4、包内没有这层注入」的版本前提上，
  该前提在 5.11.7 已消失；现在两域出站头集与真机一致（小程序口径仍先撤这三头）。
  `WB2_NO_CLIENT_IDENTITY=1` 逃生开关不变。
- **链路族改为会话级稳定**：`X-Trace-ID` 与 `X-B3-ParentSpanId` 按「账号 + 会话键」派生，
  同一会话内恒定，`X-B3-SpanId` 每次调用新值；此前每请求都新造 trace，同一条用户链路
  在服务端被拆成多条互不相干的链路。补齐此前完全缺失的 `X-B3-ParentSpanId`，入站透传
  的 trace 仍优先。
- **带 BOM 的 config.json 可以正常加载**：Windows 记事本「UTF-8 带 BOM」保存的配置此前
  会让解析报 `invalid character '\ufeff'`，表现成「改了配置但没生效 / 全按默认值跑」。
  现在读取、解析、面板保存三处都在边界剥掉 BOM；状态文件的读取同样剥 BOM，避免把
  合法文件误判成损坏而回退到旧副本。

## v1.27.20（2026-12-01）

### 新增

- **状态接口透出凭证签发 domain**：同一 realm 下可以有多个签发方（www.codebuddy.cn /
  www.workbuddy.cn / www.workbuddy.ai），服务端按签发方整批清退时，只按 realm 分组看不出
  「哪一批没了」。状态接口的账号条目现在带 `domain` 字段（auth 文件里的原值），可按签发
  方分组排查；不改选号、分组与罚号口径。

### 修复

- **入站不是合法 JSON 时由网关直接 400**：此前畸形请求体（例如客户端把整段
  `POST /v2/chat HTTP/1.1` 当 body 发了）会原样转给服务端，拿回一句
  `invalid character 'P' looking for beginning of value` + 11101——从这句话看不出是谁发的，
  还白跑一次上游。现在读完 body 先剥 BOM 再校验，非法直接 400 `invalid_request`，并在错误
  里回显开头 48 字节（按 rune 边界截断）；带 BOM 的合法 JSON 照常转发。
- **no_pick 日志改在最终错误码定稿后打**：此前选号失败就地打日志，文案写死「快速失败
  （503）」并附「healthy>0 说明…」，但同一处失败最终可能回 400（全池该模型繁忙）或
  `upstream_restriction_wave`。现在日志延后到响应码定稿后输出，带真实 `status` 与 `code`，
  去掉与响应不符的固定断言；同成因不同错误码分别限频，不再互相盖掉。

## v1.27.19（2026-11-26）

### 优化

- **面板静态资源支持压缩与 304，首屏字节降 68%**：四个内置文本资源此前是裸传且每次全量
  重下——`index.html` 98 KiB、`app.js` 205 KiB、`mobile.css` 20 KiB、`mobile.js` 13 KiB，
  合计 337 KiB；同时没有 `ETag` / `Last-Modified`，`no-cache` 要求回源校验却无校验器可
  对比，刷新一次又是 337 KiB。现在这三件事一次补齐：
  - **启动时预压缩**（gzip，运行时零 CPU）：实测 337.1 KiB → 109.3 KiB（省 68%），
    `index.html` 压到 1/4，其余三个压到 1/3 左右。
  - **强 ETag + 304**：内容未变时回 304、0 字节（304 不带 `Content-Encoding` /
    `Content-Length`，避免被当成截断），页面与 API 的安全头照旧下发；资源引用本身带
    `?v=<版本>`，发版即换 URL，不会出现「升级后还跑旧脚本」。
  - **显式 `Content-Length`**：不再回落 chunked，浏览器拿得到体积、也有复用判据。
  - 协商正确性：`Vary: Accept-Encoding` 必带（否则中间缓存会把压缩版发给不支持的客户端），
    `gzip;q=0` 视为拒绝、`*` 通配接受；**压缩只作用于面板静态资源**，SSE 与
    `/panel/api/*` 一律不压——压缩缓冲会毁掉流式首包。

## v1.27.18（2026-11-26）

### 修复

- **工具配对的三个「断轮」形态不再把 11148 带回服务端**：三者都会让服务端判
  `tool_call_sequence_broken` 并顶死整条会话，客户端每次重试重放同一段历史、换号也无效。
  ① 相邻两批调用里后一批**带正文**时以前不合并（只在后一批无正文时合并），前一批成了
  「声明了调用却没有结果」；现在只要前一条已声明调用，紧随其后的 assistant 一律并批
  （正文按原序拼接、调用并批），合并写进副本、不改客户端报文。② 对不上本批调用的孤儿结果
  以前会让重排**提前收手**，导致它后面的合法结果停在原位、中间还夹着插入消息；现在孤儿
  结果先暂存后移、不遮挡后续结果，最后整条删除。③ 同一 `call_id` 的重复结果以前全部保留，
  现在只留第一条（服务端一个调用只认一条结果）。
- **账号池的冷却标签不再把熔断显示成限流冷却**：原来拿前端现算的浮点秒跟服务端的
  `cool_remaining_sec`（向上取整的整秒）比大小，条件恒为 false，只有熔断的账号一直显示
  「限流冷却」。现在比较两个前端时间戳（谁截止更晚谁优先），两个时间戳都拿不到时按服务端
  的 `cool_kind` 枚举兜底。
- **模型目录降级不再每轮刷一行 WARN**：企业端点永续 500、由 `/v3/config` 接住时目录照常
  下发、功能正常，但每轮刷新都重打一行 WARN，几天几十条把真故障淹掉。现在同一路降级在
  进程内只报一次，降级文案补一句「catalog served normally」；恢复后再失败要等重启才重新
  告警，逐次可见性看每轮的 warm model rates 日志与面板的目录来源。
- **同域同名的优惠模型在模型列表里补上标签**：`hy4-flash-free` 与 `hy4-flash` 显示名都是
  「Hy4 flash」，一个限时免费、一个收费，只认 `name` 的客户端里两行长一样，选了免费那行
  可能实际发出付费 id。现在同域内与兄弟重名且带优惠标签的条目会在 `name` 后补
  「（限时免费）」这类标签，`id` 不变；名字唯一、跨域同名、无标签的条目一律不碰。
- **Trae 客户端的系统提示首句不再被判为非官方渠道**：服务端按「interactive agent in
  TraeCode」这一连续短语识别（400 `11-128`）。现在出站前把整句前缀改写为
  「You are an interactive agent」，句子其余部分与行为指令原样保留；正文里零散提到
  TraeCode 不受影响。

## v1.27.17（2026-11-23）

### 修复

- **工具 schema 里的 JS 正则转义不再让整包 tools 被拒**：REA 等客户端给本地路径字段挂
  `^[^\uD800-\uDFFF]*$`，Go/RE2 没有 `\u` 转义，服务端按 RE2 解析即 400/11129
  「工具定义不合规」——整颗 `tools` 被否，客户端所有工具都用不了。现在出站前把
  `\uXXXX` / `\u{XXXX}` 译成等价的 `\x{...}` 并验证可编译，`patternProperties` 的键
  同口径处理；译完仍编不过就丢掉这一条 pattern（放宽一条本地校验正则，好过整包工具作废）。
- **schema 规整不再改写客户端声明的数据**：`properties` / `$defs` / `dependentRequired`
  等容器自身的键是属性名，此前递归时被当关键字处理——属性名叫 `minimum` 的字段会被直接
  删掉，`default` / `const` / `enum` 里的对象也会被改写。现在区分「容器 / 数据 / 关键字」
  三类：容器只下探子 schema，数据关键字整块跳过，`const: null` 保留。
- **弱类型 schema 关键字取值纠偏**：`minimum:"1"`、`uniqueItems:"true"`、`description:123`、
  `additionalProperties:"false"`、`enum:"x"` 这类弱类型客户端序列化产物会被服务端判 11129；
  现在数值 / 布尔 / 字符串关键字一律纠成合法类型，纠不动就删键；`null` 取值的关键字
  （`description: null` 等）一并剔除。
- **11102「模型 id 不存在」不再轮转全池与锁模型**：11102 是**模型级**答复（同一 body 换遍
  全池同一句），此前与 11158「账号类型无权限」共用一套处置：每个号白打一次服务端、每个号写
  一笔 (账号,模型) 负缓存——一次写错的 id 就把该模型从全池锁掉，末端还提示「换另一个号重试」。
  现在 11102 归请求级：不轮转、不罚号、不写负缓存，400 透传服务端原文，并点名「id 大小写敏感、
  换号无用」；11158 保留轮转与负缓存（换到有权限的号真能成功）。
- **11103「模型后端未启用」不再烧号**：该码指模型的服务端后端没启用/配置不全，与账号无关
  （实测 25 个号轮转 25 次同一句）。此前落通用 4xx 兜底，每个健康号白记一笔连败（5 次达阈
  降权出池），末端 503 `no_healthy_account` 把「换个模型」报成「账号都挂了」。现在归请求级
  fail-fast 400，提示换号无用、请换模型。
- **同一轮的助手正文与工具调用合并回放**：Codex 类客户端一轮里先给一句进度正文、再单独发
  `function_call`，回放成了两条相邻 assistant。Kimi/GLM 系会在「进度那一句」处收尾，工具
  永远不被调用而网关日志一切正常。现在合并成一条 `assistant(正文 + tool_calls)`，紧接着
  工具结果；隔着 user/tool/system、两条都有正文、数组正文（多模态块）一律不合并。

## v1.27.16（2026-11-20）

### 修复

- **`upstream.header_timeout_seconds` 现在真的生效**：`Client.ChatHTTP.Transport` 外层包了
  `headerCaseTripper`（值类型），`main.go` 里的 `.(*http.Transport)` 断言恒为 false，赋值被
  静默跳过——配置从接线那天起就没生效，聊天首包超时长期硬编码 60s。配置 180s 的部署实测
  仍是 60.2s，大 prompt（30 万 token 级）请求被系统性错杀成 503 `upstream_timeout`。
  现在由 `upstream.SetChatHeaderTimeout` 剥掉包装再写入；写不进去会打 WARN，不再静默。
- **首包超时不再把会话钉死在同一个账号**：超时分支按设计「不罚号、不轮转」（全局慢时正确），
  但单账号被上游限速与全局慢无法区分，叠加粘性 TTL 被活跃请求不断刷新、缓存亲和只统计成功，
  会话会永远回到同一个号——实测连续 11 次 503 横跨 27 分钟、全部同一账号、其余 8 个健康号零请求。
  现在按「会话 + 账号」统计连续首包超时，达 2 次即解绑该会话的粘性与缓存亲和，
  下一次请求重新选号；账号本身不记连败、不进冷却。首包一旦成功即清零计数。

## v1.27.15（2026-11-20）

### 修复

- **Responses 流的收尾语义与客户端判定对齐**：`/v1/responses` 此前只把 `response.status` 写成
  `incomplete`，事件名仍发 `response.completed`。客户端按**事件类型**判收尾，于是把「被截断」
  当成正常结束——不提示、不再续跑，表现为任务做到一半停住、必须手动发一句「继续」。现在：
  ① 截断（`length` / `max_tokens` / `content_filter`）统一以 `response.incomplete` 收束，
  `incomplete_details.reason` 如实区分 `max_output_tokens` 与 `content_filter`，output item 自身
  也标 `incomplete`；
  ② **只有思考、没有正文也没有工具调用**时改判 `response.failed`（`empty_reasoning_only`），
  不再发 completed——那种形态本质是「想完但没产出」，发 completed 会让 Agent 客户端以为这轮
  没什么要说的、直接收尾；
  ③ 截断时补一条 WARN，便于在运行日志里区分「额度截断」与「模型自己停」；
  ④ 上游给了工具调用分片却缺函数名时补一条 WARN，避免「工具调用被丢掉」在日志里完全无痕；
  ⑤ 客户端声明 `custom(freeform)` / `namespace` / 托管类工具时不再一律丢弃（见下条）。

### 新增

- **`/v1/responses` 支持 `custom(freeform)` 与 `namespace` 工具**：Codex 的 `apply_patch`
  声明的是 `{"type":"custom","name":"apply_patch"}`，此前被当成不支持的类型直接丢掉——模型
  没有可调用的补丁工具，只能把改动当正文说出来，客户端看到「模型说一句就停」，任务做一半
  要人手动发继续。现在：
  - custom 工具降级成「单 `input` 参数」的 function 送给上游（描述里追加 freeform 提示与
    grammar 原文），回程还原成 `custom_tool_call` item 与 `custom_tool_call_input.*` 事件；
  - 载荷形态不可信（多键 JSON / 非字符串 / 半截）时 item 标 `incomplete` 且不下发内容——
    freeform 载荷会被客户端直接执行（打补丁），宁可让它看到失败；
  - `namespace` 工具组摊成扁平 function（重名加稳定后缀并登记还原表），回程把模型的
    `ns__name` / `ns::name` 还原成 `name` + `namespace`，客户端按二元组才能派发到执行器；
  - 历史 input 里的 `custom_tool_call` / `custom_tool_call_output` 一并映射成 chat 的
    `tool_calls` 与 `tool` 消息，多轮重放不再丢上下文；
  - 托管工具（`web_search` / `image_generation`）仍不下发（本库没有对应执行器），但会留
    一条 WARN 说明被忽略，不再静默消失。

## v1.27.14（2026-11-19）

### 修复

- **工具定义 / 工具历史类错误不再被当成账号故障**：客户端声明的工具被服务端整体拒收
  （schema 形态不合规、工具名带点或重名）以及 `tool_calls` 与 `tool` 结果对不上时，
  服务端返回的是 400 业务码，但网关只登记过「请求体解析失败」这一种。这些码落到通用
  4xx 兜底后会被当成账号级失败处理：每个健康账号白记一笔连败（达阈降权出池）、整池
  轮转一遍，最后回 503 `no_healthy_account`。客户端据此把必然失败的请求当成「稍后重试」
  反复重发，运维按 503 去查账号，查到的却是一池健康号。现在这几类统一按请求级处理：
  不冷却、不熔断、不计错、不轮转，立即透传服务端原文回 400，并给出指向 `tools` /
  工具历史的 `gateway_hint`；模型供应商拒绝参数（同属确定性请求错误）一并按同口径处理。
  流式首帧 `error` 帧改为先按业务码定类，措辞不含已知标记时也不会再判成普通 4xx。
- **`503 no_healthy_account` 带上成因拆解**：池子里有十几个有余额的号，客户端却只看到
  一句「没有可用账号」，而背后可能是账号冷却、暂停选号、在途名额占满、积分保底，或者
  本次请求已经轮转试过——四类的处置完全不同（等窗口 / 恢复暂停 / 提并发 / 调阈值），
  面板上这些号看起来却全都正常。现在选号失败时按选号的实际判据顺序给每个账号归一类，
  计数同时进 503 的 `gateway_hint`（`no_pick{total=… cooling=… paused=…}`）与一条限频
  WARN 日志；归类顺序与选号一致，不会出现「选不到」与「归到哪一类」互相矛盾。

### 变更

- **国内版出站补齐桌面端身份三头**：客户端版本早已对齐 5.11.3，请求头集却还停在旧版
  —— RPC / 计费 / 上报各族只带版本号，没有桌面端随包注入的 `X-Client-Version` /
  `X-Client-Platform` / `X-Client-Product`，出站是「新版本 UA + 旧头集」这种官方客户端
  不会出现的组合。现在国内账号在 chat、刷新、计费、上报、模型目录等出站路径统一带上
  这三头；国际账号一条不发（其分发包没有这层注入，套用国内形态等于凭空多一层指纹）。
  成长任务的小程序口径会先撤掉三头再打 `X-Client-Platform: miniprogram`，避免发出
  「桌面版本号 + miniprogram」这种谁都不像的组合。
- **新增 `WB2_NO_CLIENT_IDENTITY=1`**：整体退回「只对齐版本号、不发这三头」的旧头集，
  供服务端调整判定口径时应急使用，不必回滚二进制。

## v1.27.13（2026-11-17）

### 新增

- **任务中心新增实时任务卡**：此前要看任务进度必须先有人动一下——「后台任务」只在作业
  跑过之后才有内容，「扫描待办」得手动点，看板永远滞后。现在任务中心顶部多一张卡：进页面
  即向每个启用账号查一次任务表（只读），45 秒内复用缓存，可切 45 秒 / 2 分钟 / 5 分钟 /
  关闭，也可点「立即刷新」穿透缓存；轮询只在本页可见且浏览器在前台时进行，切走就停；
  单个账号读取失败只标在它自己那行，不影响整块看板。小程序口径取不到时自动回落默认口径。

### 修复

- **账号详情与实时任务的任务口径统一**：国际版账号此前在「账号详情」里恒显示「没有任务」，
  而「实时任务」按小程序口径能读到真实进度，两个视图自相矛盾。现在详情读同一份列表并标为
  只读：进度看得见，但接受 / 领取 / 一键完成按钮全部隐藏——该活动在国际版未开放，点了只会失败。
- **实时任务的表格排版**：任务行按账号分组；进度 / 状态 / 奖励三列固定为 128px / 104px /
  168px，任务列吃剩余宽度，奖励拆成「积分」「能量」两行并整体右对齐，数值才真正成列；
  任务名之下第二行显示「任务码 · 说明」并允许两行截断，长说明不再在半句话处被省略号切断；
  窄屏下表格自身横向滚动，不挤压内容。
- **异常与空状态**：账号读取失败时分组行标出「读取失败」并给出原因行，顶部汇总用红色标出
  失败数量；无奖励的任务显示弱化的「—」，奖励列不再出现空格子；没有任务时显示「该账号暂无任务」。

### 变更

- **实时任务的视觉与结构**：分组行用浅底 + 首字母头像 + 名称 + 领域标签 + 汇总（未完成 /
  可领取 / 已领取，只显示非零项）建立层级；进度改为细进度条 + 数字，状态改为带底色胶囊；
  卡片内部限高 460px 滚动、表头吸顶，账号再多也不会把整页顶长；次要文字提到 --ink-2
  保证对比度；新增一处 180ms 入场动效与自绘滚动条。

## v1.27.8（2026-11-17）

### 修复

- **工具结果排在调用之前时自动回位**：部分客户端经本地代理转发 `/v1/responses` 时，
  `function_call_output` 会排在对应的 `function_call` 之前，适配器按输入顺序拼接后
  出站即「tool 结果在前、assistant 调用在后」。服务端按位置配对，判
  `11148 tool_call_sequence_broken` 并顶死整条会话（换号无效）。出站配对管线新增
  第一步 `reorderEarlyToolResults`：只把早到的结果挪到所属 assistant 之后、其后连续
  tool 结果之后，不改内容、不改同批相对顺序；顺序本就正确的请求零改动零分配。
  原有的「重排插入物」与「清孤儿」两步都盖不住这种倒置——前者只从 assistant 起始
  处理，后者因两侧 id 都在判配对完整而放行。

## v1.27.7（2026-11-16）

### 修复

- **夜间任务候选按真实余额收窄**：`/status` 的 `credits` 改为「可用量」后禁用号恒为 0，
  而夜间任务在参与候选里按余额挑 Top-N 时，禁用号（开启「包含禁用账号」时）同样要跑
  保号任务，沿用可用量会把它们统一压到末尾、改变既有分配顺序。改为按真实快照
  `credits_raw` 排序，并补一条禁用号参与排序的用例。

### 变更

- **`/status` 只取一次账号快照**：`accounts` 与 `credits` 汇总共用同一份数据，避免并发
  窗口内某个号刚好被禁用/复活时两处数字自相矛盾，也省去一次 `statusOf` 遍历。
- README 的 `/status` 端点说明补齐 `credits` 的四个汇总字段。

## v1.27.6（2026-11-16）

### 修复

- **禁用账号不再把冻结积分算进可用额度**：账号被封后余额停在最后一次成功刷新的快照，
  此前 `/status` 的 `credits` 直接返回该值，面板顶部合计、积分保底与外部消费方都会把
  死钱当成可用额度（且不报错，只给出看似合理的数字）。现在 `credits` 表示**当前可用量**
  （禁用号一律 0），真实快照移到新增字段 `credits_raw`，供面板 tooltip 与内部轮换判断
  使用；暂停号不受影响。`/status` 顶层同时新增 `credits.available / snapshot / quota /
  by_realm` 汇总，外部集成不必自己遍历账号再求和。
- **桌面端行为上报的版本指纹按账号域对齐**：`/v2/report` 的 `ideVersion` / `commit` /
  `releaseDate` 与出站 UA 此前恒用单一旧版本，与聊天链路声明的版本自相矛盾。现在
  CN 按 5.11.3（commit `ecace0f7`）、国际版按 5.9.4（`fa0a0901`）分别取值，
  `X-IDE-Version` 与桌面 UA 同源。
- **任务回读在默认列表未命中时回落小程序口径**：任务中心改版后常规任务也可能只在
  小程序口径列表下发（`Library_read` 即如此），此前只在白名单任务码上回落，导致这类
  任务被误判「该账号没有此任务」而整项跳过。现在默认列表未命中后无条件再查一次
  小程序口径；`wb_wechat_oa_subscribe_task` 登记为小程序口径任务，接受与领奖走对应端点。

### 变更

- **出站版本段跟上 5.11.3 分发包**：国内版客户端段 5.9.3 → 5.11.3，内置 CLI 段
  2.165.0 → 2.176.0；CLI 段改为按账号域取值——国际分发包仍是 5.9.4 + 2.165.0，
  避免拼出官方不存在的组合。README、配置注释与面板提示同步。

### 可观测

- 手动全量余额刷新完成日志带上调用来源（`src` / `ua`），可区分浏览器误触、留在旧
  标签页的机器，或持有面板 key 的脚本。

## v1.27.5（2026-11-15）

### 新增

- **按域封号潮暂停闸门**：同一域 15 分钟内多个不同账号被限制时，暂停该域派发（进程内状态、
  重启清零），避免轮换把剩余健康号逐个撞死。阈值按本域可用号数的 1/10 缩放（下限 2），
  首次暂停 30 秒、连续触发 2 倍退避封顶 10 分钟、平静 30 分钟清零；暂停期间返回 503
  `upstream_restriction_wave`，`Retry-After` 为真实剩余时长。

### 修复

- **「全部接受」不再只报请求成功**：报名请求补 Web 端标记；接受后回读任务状态，只把真正变成
  「已接受 / 已完成」的任务计入成功数。国内号若 `/v2` 接口回成功但状态不落库，自动改用 Web
  成长中心口径（`webBase` + `/activity/growth/tasks/accept`，带 `Origin` / `Referer`）重试未生效
  的任务；小程序口径按 task_code 去重，避免同一任务重复报名。
- **领奖返回 0 积分/0 能量时不再直接报「已领取」**：回读任务状态（默认口径 + 小程序口径）确认后
  再给结论：已领取 → `already_claimed`；已提交但状态未更新 → `credited=false` 并提示稍后重试；
  读取失败 → 明确返回「无法确认是否到账」。
- **停机时等待后台落盘 goroutine 真正退出**：`Close()` 关闭 flusher 后立即返回，周期检查点可能
  仍在写 `state.json` 的临时文件；进程退出或测试清理目录时会与之并发。现在 Close 等 goroutine
  退出后再返回。
- **国际版任务按实际情况收口**：核对国际版网页端没有成长任务活动，列表接口返回的 5 条只是模板，
  报名与领奖都不生效。面板对国际号返回空任务列表（只读），扫描、队列、补领与一键完成一律跳过，
  不再出现「点了全部接受、状态却不变」的误导。

## v1.27.1（2026-11-14）

### 修复

- **数字型 `user_id` 不再被当成「未提供」**：`callerIDOf` 原来只认字符串，而
  `encoding/json` 解出的数字是 `float64`，用数字用户 ID 的 SDK 会退回「不掺入派生键」，
  跨用户撞键的洞只是换了批客户端。新增 `scalarID` 归一字符串/数字（整数按整数输出，
  保证同 ID 键稳定）；对象/数组/bool/null 仍视为未提供，不做猜测。
- **`Close()` 不再重复写盘**：`flushForce` 原先在 `closeOnce` 之外，`defer p.Close()`
  与信号路径重复 Close 会写两遍 state.json 并多推一次 Redis 镜像；已移入 `Do` 内。

### 优化

- **消除了选号触发的 state.json 写放大 + 崩溃安全网**：调度游标（round-robin / sequential 的位置）此前
  每次选号都置 dirty，有流量时 flusher 每 5 秒重写并 `fsync` 一遍几乎不变的 `state.json`。
  现在游标只作为运行态维护，**停机时由 `flushForce()` 统一落一次**：稳态不再产生任何
  调度相关写盘，重启后仍从下一个号继续（`TestOrderedPersistenceLocalAndSnapshot` 契约不变）。
  另加 10 分钟检查点（`cursorCheckpointInterval`）：kill -9 / OOM 最多丢 10 分钟轮询进度，
  不会退回起点。新增 `TestCursorPersistsAtShutdownOnly` 与 `TestCursorCheckpointWritesPeriodically`
  分别钉住「运行期不落盘 / 停机能续上」和「检查点会写」。

## v1.27.0（2026-11-14）

### 修复

- **不同下游用户不再被钉在同一个账号上（粘性键加细）**：派生粘性键原来只哈希
  `system + 首条 user`，两个用户开场白相同（`hi` / `你好` / 同一套脚手架模板）就得到
  同一个键——第一个用户绑到账号 X 后，第二个用户也被钉在 X 上，缓存、配额与上下文全
  串在一起。现在把 `metadata.user_id`（其次顶层 `user_id`）掺入派生键：不同用户分槽，
  同一用户的同一段对话仍然稳定；两者都没有时键与改动前逐字节相同，老客户端零回归。
### 优化

- **大前缀不再反复全量重算（缓存亲和）**：上游前缀缓存按账号隔离，会话粘性在账号级故障
  （401/403/429、6004 模型限额、熔断）时会解绑，下一轮换号即 0–12% 命中，几十万 token
  前缀重算。新增进程内缓存亲和表：某会话在某账号上确实命中过（`hit > 0`、`prompt ≥ 1000`）
  就记住并续期 30 分钟；粘性已解绑时优先回到该账号。只在无绑定时提供候选，账号不可用仍
  走既有回落轮换，不改变失败语义；整段未命中会清除记录，避免钉住已过期的缓存。

## v1.26.0（2026-11-14）

### 新增

- **支持 OpenAI Responses 协议（`POST /v1/responses`）**：Codex CLI 一类只走 Responses 的
  客户端不再需要前置 new-api 做协议转换。入站请求翻成 chat 请求体后复用同一条主链路——
  选号、在途租约、token 刷新、错误冷却、会话粘性、前缀缓存、计费、请求日志、工具标记修复
  全部继承；出站把 chat SSE 逐帧翻成 Responses 事件流（reasoning / message / function_call
  三类 item，带单调 `sequence_number` 与 usage 映射）。非流式请求在网关侧聚合成单个
  `response` 对象。`previous_response_id` / `item_reference` / `input_file` 明确回 400
  `unsupported_feature`；非 function 工具剔除（网关无法执行，保留只会让上游 400）。

### 修复

- **`/v1/responses` 流量进不了账本**：请求日志白名单此前只挂 chat 与搜索，表现为「面板请求
  记录空白、stdout 无流水行、归档无事件，积分却在掉」。端到端断言钉住 `X-Request-Id`、
  `path`、`model` 三处，防止回归。
- **非流式 Responses 请求错误时回 `200 + 错误体`**：`Flush()` 在 net/http 与 httptest 里都会
  隐式提交 200，翻译层的「延迟判定」被提前破坏，客户端会把错误当成功去解析 `output`。现在
  只在「已判定 SSE 且客户端确实要流式」时向下 flush，上游 error 帧统一收敛为 502。
- **chat 侧响应头在翻译层被吞**：429 的 `Retry-After`、SSE 的 `Cache-Control` /
  `X-Accel-Buffering` 现在回写到真实 writer（`Content-Length` 除外，翻译后长度必变）。
- **嵌套形态的工具声明写出非法结构**：`{type:function, function:{...}}` 此前只把内层对象塞进
  `tools[]`，上游按「缺 type 的工具」判 400；现已保留外层包装，回显仍是客户端原形态。
- **回显字段失真**：`parallel_tool_calls` 不再硬编码 `true`；`text.format` 按客户端原形态回显，
  不再多包一层 `json_schema`。
- **已关闭 item 的迟到追加**：`output_item.done` 之后到达的正文/思考另起 item，工具参数丢弃，
  避免「done 之后还有事件」的错序流让客户端按 `output_index` 归并错乱。

## v1.25.1（2026-11-12）

### 修复

- **Buddy_App 成长任务不再停在 0/1**：进入事件的 `isFirstPage` 由字符串 `"1"` 改为布尔 `true`。
  服务端收紧上报格式校验后，字符串形态会让整条事件被丢弃（响应仍 2xx，body 里是
  `dropped=1 / invalidIndices=[2]`，正是五连事件的第三条），任务判据吃不到、进度永远 0/1。
- **面板签到按回执分四态**：`checkin_state` 新增 `checked / already / skipped / failed`。
  重复签到不再显示「签到完成」——今天早就签过时上游一个积分都没发，现在提示「今天已签到，
  无需重复」；失败文案只取上游 msg，不再把 `upstream client (http 400): {...}` 整段塞给用户。
  同时 `IsAlreadyCheckin` 改为失败文案优先：「签到失败，已签到天数不足 7 天」此前会被判成
  幂等成功、把今日按钮置成「已签」。
- **额度耗尽提示不再承诺「等签到恢复」**：国际版没有签到活动，积分只能靠充值恢复；
  提示改为区分国内（次日签到）与国际（需充值）两条路径。
- **清洗服务端注入的身份指令回流**：模型在思维链里复述的身份指令会被客户端带回历史后
  原样出站，形成「声明 → 进历史 → 再看到 → 再声明」的循环。新增两条规则（祈使句整句换
  中性表述、剥离 `<model_identity>` 标签），挂在通用门控上以覆盖 assistant 消息；
  `"Do not identify yourself as an AI."` 这类合法约束原样保留。

## v1.25.0（2026-11-11）

### 修复

- **请求级错误不再解绑会话粘性**：内容拦截 / prompt 超长 / 图片无效 / 参数错 /
  11151 空 text 段只释放租约，不解绑会话粘性。这些错误与账号无关（同一个 body 换
  任何号都会撞），此前统一走 `fail()` 会把会话换到另一个号上——上游前缀缓存按账号
  隔离，十万~几十万 token 的前缀从头重算（实测同号命中 97-99%、换号 0-12%），观感
  就是「报错一次之后缓存再也不生效」。账号级故障（401/403/429 冷却、熔断、连败）
  仍解绑换号。
- **上游把一个 `data:` 行塞成多个 JSON 时自动拆分**：粘帧（`data: {a} {b}`）会让
  客户端按 SSE 规范把整行当一份 JSON 解析，直接失败在第二个对象上、整轮对话作废。
  现在拆成多个独立事件透传；拆不动的半截帧保持原样并留一行 WARN，不产出半截对象。

### 新增

- **签到瞬时失败自动补签**：上游偶发返回 500「签到失败，请稍后重试」，而签到自身的
  内联重试只有 2s/4s，覆盖不了分钟级沉降，旧逻辑要等下一轮排程（12 小时后），漏一天
  即断连登。现在主批收尾后第 10、40 分钟各补签一次：补签前查本地 `checkin_done`
  跳过已签；只排 `IsTransientBilling` 判为瞬时的错误（业务拒绝如企业号 10001 不排）；
  后台 goroutine 随 ctx 取消立即退出，不阻塞主排程与优雅停机。
- **`/v1/models` 透出 `promo_factor` / `promo_credits` / `promo_label`**：与面板
  `/panel/api/models` 口径一致。`credits` 是牌价倍率，`promo_*` 才是当前生效折扣；
  `promo_factor` 用非 nil 判断，`0`（限时免费）必须能被第三方客户端读到。无优惠时
  三个字段都不写。

### 依赖

- `klauspost/compress` 1.17.4 → 1.20.2（经 `utls` 可达，消掉 GO-2026-6865）。

## v1.24.10（2026-11-10）

### 新增

- **更新提醒**：面板每 6 小时查一次 GitHub Releases 的 latest tag，与进程内版本比较；
  有新版本时在顶栏显示提示条（版本号、更新说明链接、忽略此版本）。结果并入
  `/panel/api/overview` 下发，前端复用已有的 5 秒轮询，不新增请求；后端有 6 小时缓存，
  检查失败只记录 `update.error`，不影响面板其它功能。
- **面板一键更新（可选）**：配 `WB2API_WATCHTOWER_URL` 后，提示条上的「立即更新」会
  POST 到旁路升级器（watchtower HTTP API 模式），由它拉新镜像并重建本容器；
  未配置时按钮降级为「复制命令」（`docker compose pull && docker compose up -d`）。

### 设计边界

- 面板**不挂 Docker socket、不执行 docker 命令**：容器内没有 docker CLI，而给面板
  socket 等于把宿主 root 交给一个 HTTP 服务。升级动作由旁路容器执行，socket 只给它，
  且只更新带 `com.centurylinklabs.watchtower.enable=true` label 的本容器。
- 版本比较按数字段逐位（`1.24.9` < `1.24.10`），剥掉 `v` 前缀与 `-panel` 后缀；
  无法解析的段按 0 处理，宁可漏报不误报（误报会让用户反复看到升不上去的提示）。

### 配置

`WB2API_UPDATE_CHECK`（默认 1）/ `WB2API_UPDATE_REPO` / `WB2API_UPDATE_INTERVAL`（默认 6h）/
`WB2API_WATCHTOWER_URL` / `WB2API_WATCHTOWER_TOKEN`，说明见 README「升级与更新提醒」。

# Changelog

本项目的版本变更记录。更早版本的发布说明见
[GitHub Releases](https://github.com/jin66god/workbuddy2api-panel/releases)。

## v1.24.9（2026-11-10）

### 修复

- **传输层失败记到出口，不再顺着轮转给每个被选中的号记连败**：拨号 / TLS 失败发生在
  服务端看到这个号之前，不携带任何「这个号坏了」的证据，而直连出口由本域全部账号共用。
  此前无条件 `NoteFailures(acct.UID)`，一次几秒的链路抖动会被 `MaxRotate` 放大成 3 个号的
  连败，两轮就把池子推向 `degradeThreshold` 降权。改为新增 `internal/pool/egress.go`
  （键 `direct:<realm>`、60 秒窗口、不落盘）+ 秒级阶梯 `egressBackoff`（1s 起、翻倍、
  封顶 15s），连败达 4 次直接 503，不再空转换号。搜索端点的同类分支（`search.go`）一并
  归因到出口。
- **cockpit 导入接住三种真实形态，全新部署不再首次导入就 ENOENT**：旧实现只认「顶层数组
  + snake_case」，而单账号详情导出是 `{account,auth}` 嵌套驼峰、部分工具导出是信封或
  `{"<uid>":{…}}` 字典。新增 `decodeCockpitAccounts` 统一归一；补
  `os.MkdirAll(AuthDir)`（login.go/apikey.go 都有，唯独导入漏了：`auths/` 尚不存在时
  写盘直接 ENOENT，而启动日志一切正常）；`expires_at` 按 1e11 分界归一毫秒（单账号详情
  是秒级，此前无条件 `/1000` 会把有效期算成 1970，账号一进池就「已过期」）。信封键
  （`accounts`/`data`/…）不再被当成 uid。
- **11151 空 text 段：出站前补位，漏网时按请求级错误 400 透传**：服务端对空串 / null /
  缺失的 text 段判硬 400，且**字符串 content 以 `[` 开头会被当 parts 嗅探**——工具结果
  里的表单抓取正是这个形状。新增 `empty_text_part.go` 只补值不删段（填一个空格），并新增
  `ErrEmptyContent` 分类：同一 body 换任何号都会被同一处拒绝，不再轮转放大、也不再把它
  伪装成「账号不可用，稍后重试」。
- **只发 `metadata.user_id` 的客户端也粘账号，前缀缓存不再全量 miss**：这类请求被
  `ExtractKey` 的 anti-monopoly 闸判成无会话键，此前既不绑定账号、`convID` 也为空 →
  每轮换号 + `prompt_cache_key` 退化成每账号一个常量槽。新增 `session.DeriveCacheKey`
  （system + 首条 user 的内容哈希），绑定 / 解绑 / 成功重绑与会话头聚合键统一改用它；
  派生键是**对话级**，同一 user 的并行对话首条 user 不同则键不同，不复活 user 维度粘性。
- **Kimi / GLM / MiniMax / MiMo / Step / Space-Bunny 补 `reasoning` 镜像**：这些家族按
  `reasoning` 读历史，客户端只发 `reasoning_content` 时服务端看到「assistant 没思考」，
  多轮一致性校验会挂。新增 `reasoning_mirror.go`，只镜像已有的非空值、绝不新建字段或填
  占位（与 deepseek 那份「补齐含占位」的纪律刻意分开）；带 `cn:`/`global:` 前缀的模型名
  先剥前缀再匹配。
- **资料接口空昵称不再静默成功，并兼容顶层平铺响应**：`/console/account` 实测有
  `{code,data:{…}}` 与 `{uid,nickname}` 两种形态，旧实现只看 `data`，平铺响应会得到空
  对象；空昵称又被当成成功返回 `""`，而 `SetNickname` 对空串返回 false——既不算更新也
  不算失败，整批都拿不到昵称时日志一行都不打。改为 `doJSONRaw` 交出原始体判形态、空昵称
  按失败返回。

### 工具

- **`scripts/cache_audit.py`**：按输入档位审计前缀缓存命中率，把「冷启动必然 miss」与
  「暖会话被打断」拆开算，给出暖会话打断率——用来验收上面那条派生键修复的真实收益。

## v1.24.8（2026-11-08）

### 修复

- **小额请求的积分扣减不再被四舍五入抹掉**：`NoteModelCost` 此前用 `int64(credit+0.5)`
  逐笔取整，而真实请求的 `credit` 普遍小于 0.5（线上实测 0.06~0.34，只有长文/大请求才上 1），
  于是每一笔都取整成 0——`credits`、`creditsExpiring`、按日到期批次**永不减少**，表现就是
  「一直在跑请求，但面板上的过期积分不动」。改为余数累加：单笔先进 `creditFrac`，攒够 1 分
  才落账，余数留到下次，跨请求、跨签到都不丢。100 分余额按 0.24/笔的节奏 5 笔后应为 99。
  （选号侧没有缺陷：同一时段的请求日志显示 41/43 命中快过期窗口内的 4 个账号。）
- **余额刷新「热启用」不再空转**：`StartBalanceRefresh` 在 `interval<=0` 时直接 return，
  启动时若 `schedule.balance_refresh_enabled=false` 就不建 goroutine；之后在面板打开开关，
  `SetBalanceInterval` 只写间隔值 + `poke(rearmBalance)`，而那个 channel 没有接收者——
  界面如实显示「每 5 分钟后台刷新」，实际永远不刷新，`credits_expiring` 与到期快照冻结。
  改为：关闭态也常驻 goroutine 等唤醒（`CompareAndSwap` 保证只起一次），`interval>0` 时才做
  启动首刷。`StartTaskSweep` 同一处写法，一并修。
- **零值时间戳不再渲染成「1065495620 分钟前」**：`balance_refreshed_at` 为 Go 零值
  （`0001-01-01`）时，前端 `new Date()` 得到负数毫秒，算出的分钟数是个天文数字。加
  `at > 0` 守卫：从未刷新过就不标注年龄。

### 可观测

- **「开了优先但没有快过期候选」限频告警**：`prefer_expiring` 开启却一个候选都匹配不到
  （窗口为 0 / 刷新没跑 / 最早批次已过期）时，`pick` 每 30 分钟打一条 INFO，直接点明是
  哪一类原因，不必再从面板数字反推。

## v1.24.7（2026-11-08）

### 修复

- **上游断流不再伪装成正常收尾**：上游既没给 `finish_reason`、也没发 `data: [DONE]` 就 EOF
  （连接说到一半断了）时，网关此前只补一个 `[DONE]` 就当成功结束——客户端看到「内容 +
  正常结束」但 `finish_reason` 为空，Agent 侧表现就是「说到一半停了、也不报错」，只能人工
  接着催。现在流尾补一帧 `finish_reason=length`（`TruncationFinishReason`），由客户端自己
  决定续写/重试；只在本层一个终态都没发过时补，正常收尾与「给了终态但漏发 `[DONE]`」的渠道
  不受影响，空流仍走 `errEmptyStream` 原路径。
- **输出预算下限，修掉「高档位思考把自己那份额度吃光」的截断**：客户端指定 high/max 档思考
  又把 `max_tokens` 给得比该档思考还小时，上游把额度先花在思考上，正文只剩一半就断在句子
  中间（上游生产实测 `high + 2048 → think=2048 正文=2048 finish=length`，而不给额度时同一
  提示词正文 13722 token 正常收尾）。新增 `upstream/output_budget.go`：显式额度低于该档下限
  时抬到下限（minimal/low 4096、medium 6144、high 8192、xhigh 12288、max 16384），目录
  `maxOutputTokens` 更小时以目录封顶。抬的是**上限**不是目标长度，模型写完自然停；四种情形
  一律不动：没给显式额度、探活级额度（<16）、`thinking.type=disabled` / `effort=off`、档位未知。
  本库没有上游的 `continue.go` / `starved.go` 续写层，这一层是唯一防线。

### 性能

- **脱敏预检去掉 RE2 大小写折叠**：`hasFingerprint` 的兜底判据从
  `sanitizeBareHdrRe.MatchString`（给每个字节跑一遍 `(?i)` 折叠状态机）改成单遍 ASCII 折叠
  扫描 `containsFoldASCII`，字面量由正则表达式自身推导（`bareLiteralProbe`）——正则形态一旦
  不再是纯字面量即自动回落到直接跑正则，避免手抄漂移与静默漏检。本机同一份 260KB 请求体实测：
  `PrepareBodyOpt` 6.88ms → 3.03ms（-56%），`sanitizeMessages` 3.96ms → 0.45ms（-88%），
  单条 6KB 文本的预检 94.8µs → 10.2µs。上游同源取证显示这一段占请求体预处理 CPU 的 56%，
  是「并发一高就降速」的主因之一。

### 可观测

- **上游断流的归因不再被客户端断开污染**：`StreamHint` 新增 `WithClientGoneFn`，handler 传
  `r.Context().Err() != nil`；客户端自己走掉（pkill / 关页面 / idle 掐线）时上游只是被动跟随，
  不再记「上游未给终态就结束」WARN——错一次 pkill 就刷一条，会把真正的上游断流盖掉。终态照补，
  静默只针对日志。
- **`WB2API_PPROF` 诊断监听**：设成 `127.0.0.1:6060` 即另起一个只跑 pprof 的监听（默认不设
  环境变量就完全没有这个监听），供「并发一高就降速」这类只能靠真实负载定位的 CPU 问题取
  `/debug/pprof/profile?seconds=30`；用独立 `http.Server` + `DefaultServeMux`，pprof 路由不会
  挂到网关入口上。

## v1.24.6（2026-11-07）

### 修复

- **11134 供应商过载回归「不罚号、不轮转」**：上一版把 11134 单独归为 `ErrProviderUnavailable`
  并短退避换号——方向对、做法错。生产实测该错误 15 分钟内跨 6 个不同账号同时出现（provider
  级过载），换号撞的是同一个后端，白耗在途名额；更贵的是会打断**账号级** prompt 前缀缓存
  （实测同号命中 97-99%、换号后 0-12%），一段 74.9k 前缀重算远超等这几十秒。现在与
  6020/6021 同族归 `ErrUpstreamBusy`：不罚号、不轮转，并按 body 里
  `retry_policy.retry_after`（实测 40s）回 `429` + `Retry-After`，不再硬编码 5s。
  上一版临时新增的 `ErrProviderUnavailable` 已删除。
- **`ErrUpstreamBusy` 分支只释放租约、不解绑会话粘性**：排队/过载是上游容量信号，账号无过错；
  解绑会让重试落到新号并重建整段前缀缓存。真换号成功时成功分支会用 `Bind` 覆盖旧绑定，
  粘性照样跟随。6020/6021 一并受益。
- **兜底 system 不再声明身份**：`ensureConsoleSystem` 与桌面端兜底注入原先写
  `You are a helpful assistant.`——上游只校验「首条必须是 system」，正文写身份等于网关自己
  往对话里插一句人设声明，与客户端 harness 自带的并列时会被模型当成外部注入而拒绝执行
  （upstream issue #187）。改为只声明行为与语言。

### 其他

- **慢上传可见性**：读请求体耗时 ≥5s 打一条 WARN（含字节数与客户端 UA）。弱网/大 body 时
  上传耗时会伪装成「TTFB 很长」，把排障引到上游；只观测不拦截（网关仍不设 body 上限）。

## v1.24.5（2026-11-07）

### 修复

- **11134「provider 不可用」不再被当成账号级 5xx**：上游 `{"code":11134,"msg":"the model
  provider is temporarily unavailable"}` 此前落 `ErrServer` → `NoteError` 喂熔断计数，
  而 `breaker_threshold=3`、`breaker_cooldown=30m` 起（封顶 6h）——provider 抖三次就能把
  健康号打进熔断，一次十分钟的上游故障足以逐号喂满、全池停摆。新增
  `ErrProviderUnavailable`：零惩罚（不冷却/不熔断/不喂连败），照常短退避换号（不同号可能
  落到健康分片），末端 `503 provider_unavailable` + `Retry-After: 5` 并透传上游原文。
  结构化 code 判在限流关键词兜底之前：该 body 的 `extError` 可能夹带 `rate limit` 措辞。
- **换号重试按客户端剩余 deadline 收敛**：此前每跳都用固定的
  `header_timeout_seconds`（默认 120s），客户端 60s 预算的请求在第一跳撞 5xx 后，第二跳
  会带着 120s 的超时硬等，直到客户端自己取消——用户只拿到一条无信息量的 499，日志里也
  看不出上游说过什么（2026-11-07 15:07 实案）。现在按整条请求的剩余预算收敛：剩余 <2s
  直接 `504 client_deadline_exceeded`；否则本跳等头预算 = `剩余 - 1.5s`，**只覆盖响应头
  之前**（`ChatMeta.HeaderBudget`，头一到即停表），正文与长生成不受影响。无 `timeout`
  的调用方行为完全不变。

### 可观测

- **499 行增加 `phase=pre_header|streaming`**：区分「上游一直没回头」与「正文透传中客户端
  离开」，两者排查方向完全不同（前者查上游/调大超时，后者查客户端配置）。
- **`try>1` 的 `credit` 标 `(sumN)`**：多跳请求的 credit 是各跳累计观测值，不标注会被误读
  成单价异常（实案：一条 `try=2` 的 7.67 被当成单价 30 倍）。
- **新增上游劣化滑窗告警**：5 分钟窗口内 `TTFB>=8s` 占比 ≥30%，或 5xx 占比 ≥10% 且 ≥3 条，
  打**一条**聚合 `WARN`（10 分钟限频）。此前上游慢到 TTFB 中位 17.8s 时全部 `out=success`，
  日志里一条警告都没有，客户端在自己的 60s 超时里连撞后直接停摆，监控面上毫无痕迹。
- **上游错误 body 不再按字节硬截断**：`logfmt.ErrorBody` 对 JSON 保留
  `code / requestId / extError.code / msg / extError.msg` 与原始字节数，非 JSON 回落截断。
  旧实现会在第 200 字节处切出半句 JSON（实案：`"extError":{"code":"internal_error","m`）。
- **`ERR` 级别修正**：调用方断开（`context canceled` / `DeadlineExceeded` 且调用方 ctx 已结束）
  不再打 `ERR`——那是用户点停止，handler 随后按 499 + WARN 正确归因；上游自身的
  `ResponseHeaderTimeout` 仍保留 `ERR`（那一刻调用方 ctx 还活着）。
- **新增 `WB2A_LOG_LEVEL`（兼容 `LOG_LEVEL`）**：默认 `info`；`debug` 才输出诊断行。
  「声明了 tools 却零 `tool_calls`」「`reasoning_effort` 被抬到下限」降级为 debug——两者都是
  合法终态，此前占全部日志行的 7% 以上，巡检时全是噪音。

## v1.24.4（2026-11-06）

### 修复

- **日界一律按北京时间（UTC+8）判定**：新增 `internal/cst` 包，统一档位计算、签到日键、
  硬冷却「次日 04:00」、补签「昨天」、夜猫子窗口、摊开日键与请求归档切天的时区口径。
  此前这些判定跟着宿主时区走：容器跑在 UTC 时 `activity_hours=[10]` 实际在 CST 18:00
  触发，硬冷却的「次日 04:00」落在 CST 12:00（签到早已结束），夜猫子窗口整体错位 8 小时
  ——不报错，只静默少拿积分。带 `TZ=Asia/Shanghai` 的部署不受影响，裸 `docker run`
  或 UTC 主机此前一直在错跑。

### 加固

- **状态文件落盘改为掉电安全**：新增 `internal/safefile`，写临时文件后先 `fsync` 再
  `rename`，并把上一版留成 `<path>.bak`；`state.json` 读取时若内容损坏（掉电后典型的
  「长度正确、内容全 0」）自动从 `.bak` 恢复并打 WARN。此前 `pool / auth / usage /
  credithist / model_catalog` 五处都是裸 `tmp + rename`——rename 只保证原子可见性，
  不保证内容已落盘。
- **面板鉴权改为默认拒绝**：`Panel.ServeHTTP` 统一过闸，只有页面骨架与三个静态资源
  匿名放行，其余路径（含尚未注册的路径）一律 401。此前 40+ 条路由逐条包 `withAuth`，
  新增一条忘了包就是静默公开；`withAuth` 保留作二次校验。

### CI

- **`stuck-run-watchdog` 增加永久卡死运行白名单**：个别运行会被 GitHub 侧永久锁死（API 投影
  恒为 `in_progress` / `queued`，cancel 永久 409、delete 403），只要产物已完整、确认无实际影响，
  就没有必要每轮重复上报。现在支持 `IGNORE_RUN_IDS`（空格 / 逗号分隔，`none` 表示临时清空），
  命中的运行直接跳过：不尝试取消、不计入卡死数、不建 issue；已开启的 `ci-stuck` issue 会因此
  自动关闭并注明跳过了几条。`workflow_dispatch` 可用同名输入临时覆盖默认值。

## v1.24.3（2026-11-06）

### 修复

- **流式请求的客户端中断不再被记成上游故障**：客户端在拿到上游响应头之前断开（用户点停止、
  前置 CDN 回源超时、客户端自身 timeout）时，这一跳此前被当成网络抖动处理——健康账号被记一次
  连败（达到阈值即临时降权出池）、会话粘性被解绑，末端还往已关闭的连接写 503
  `no_healthy_account`，把一次客户端中断统计成上游不可用。现在与非流式同一口径：记 499 +
  `interrupted`，不写响应体、不喂连败计数、不解绑粘性；上游真正返回 4xx/5xx 时仍保留原有归因
  与账号处置，空闲看门狗掐流的上游停滞判定不受影响。
- **`config.example.json` 的抖动默认值会把防指纹功能关掉**：代码 `Default()` 把
  `schedule.balance_refresh_jitter_permill` / `task_sweep_jitter_permill` 缺省设为 `150`，
  README 字段表也写 `150`，但示例文件里显式写了 `0`。`Load` 是「先取默认值再 unmarshal 覆盖」，
  于是照示例复制配置的用户会**显式关闭**抖动，恢复成「精确每 5 分钟全账号齐射」的机器人形状。
  示例值改为 `150`，与代码默认和文档对齐（想关的人仍可显式写 `0`）。

### 部署

- **`docker-compose.yml` 补 `stop_grace_period: 130s`**：Docker 默认宽限期只有 10s，
  10 秒即 SIGKILL，`server.shutdown_timeout`（缺省 30s）的排干窗口从未真正生效，
  长 SSE 在重启 / 更新镜像时被掐成连接重置，且日志里没有「关停放弃在途请求」的 WARN。
  README 新增「优雅关停与容器宽限期」一节说明两者的层级关系与调法。

### CI

- **新增 `stuck-run-watchdog`**：每 3 小时扫描状态停在 `in_progress` / `queued` 且超过
  2 小时的运行，能取消的直接调 cancel 接口；取消不掉的汇总成一个 `ci-stuck` issue，
  正文带 run 链接与报错原文。三条分支全自动闭环：扫不到卡死运行就自动关闭该 issue；
  全部取消成功则只记日志；已有开启中的 issue 时按 run id 去重，只在出现新运行时才追加
  评论（避免同两条僵尸每 3 小时刷屏）。起因是一次矩阵腿未被创建导致 `publish` 被 skip、
  运行永远不收敛，挂了 11 小时才被偶然发现——这类死锁所有补救接口都会互相矛盾地失败
  （cancel 说已完成 / force-cancel 说不在运行 / rerun 说正在运行 / delete 403），
  只能靠监控暴露出来再找 GitHub Support。支持 `workflow_dispatch` 手动触发，
  可传 `max_age_hours` 与 `dry_run`。

## v1.24.2（2026-11-06）

### 修复

- **请求记录页不再被一条超长事件行打挂**：开启 `logging.request_archive_context` 后，请求里带
  base64 图片会产生 MB 级单行事件；旧实现用 `bufio.Scanner`（1MB 上限）读归档，超限即报
  `token too long`，整个请求记录页 / 导出返回 500。现在单行上限抬到 16MB（覆盖常见带图请求，
  仍正常解析），超过上限只丢该行、不打断同文件其余事件，丢弃条数汇总成一行日志。
- **脱敏覆盖工具描述**：此前只净化 `messages[]`，客户端自带的
  `tools[].function.description` 原样出站（工具描述与 system prompt 同源，是身份类固定模板句的
  高发区）。现在按身份类规则改写，无指纹的描述一字不动。
- **SSE 心跳注释帧补帧分隔空行**：透传上游 `: heartbeat` 后未补空行时，会与下一个 `data:` 帧
  粘成 `: heartbeat\ndata: …`；按 `\n\n` 切帧的适配层会把整块当注释丢弃，连带吞掉紧随其后的
  首个增量（工具调用首帧带 id+name 时整个调用消失）。

### 面板

- **首页轮询不再每 5 秒重建账号表**：账号与模型锁载荷没变时跳过重绘，行内备注编辑不再被
  打断焦点与悬停；保存本机备注后强制重绘一次，统计卡与到期提醒照常每轮刷新。

## v1.24.1（2026-11-03）

### 修复

- **导入企业版账号保留企业标识**：cockpit 导入新增 `enterprise_id` / `enterpriseId` 两种
  写法的读取并落盘。此前企业标识被丢掉，账号以个人号形态进入池子——导入即白签一次
  （上游 400 code 10001）、额度误走个人 `get-user-resource`（企业号返回空 Accounts，
  面板额度归零）、成长任务入队后被上游 403。
- **签到门控统一为 `SupportsPersonalEndpoints`**：登录、导入、单号签到三处不再只判
  `IsEnterprise`，静态 API Key（`ck_`/`pt_`）也不会再发起注定失败的 `daily-checkin`；
  企业版与个人号行为不变。
- **成长任务内部执行补兜底门控**：`runAutoAll` 与队列执行前复核账号形态。队列排队期间
  重新授权成企业版/静态 Key 的账号不再空跑（行为事件上游 403，且消耗真实对话配额）。
- **软限流冷却跨调用复用**：撞 429 后记一个短冷却（取 `Retry-After`，缺省 15s 递增，
  封顶 60s），同一窗口内的后续 `ListTasks` 先等到窗口结束再发请求，不再每次白撞一次
  429（此前一轮全量日志里会连续出现多条「第 1/2 次」，每条约多等 15s）。
- **签到去重**：调度器在本地已记录今日签到（登录 / 手动 / 上一轮排程）时跳过盲签，
  不再对已签账号重复发一次注定 400 的 `daily-checkin`；`lastCheckinDay` 跨自然日
  自动失效，不影响次日签到。

## v1.24.0（2026-11-01）

### 修复

- **出站 TLS 指纹对齐官方 Node 形态**：ClientHello 去掉 ALPN 与 padding（扩展 12 → 10），
  与官方 chat / report / billing / refresh 真机逐字节同形（JA3 `71dc8c…`、JA4
  `t13d0a1200_5d04281c6031_b76c5ee2507d`）。旧实现是可被 JA4 一次筛出的第三族。
  `WB2_TLS_FINGERPRINT=0` 可回滚到标准库形态。
- **`/v2/report` 改回官方 Node 形态**：不再发 `Origin` / `Referer` / `x-client-platform`
  与浏览器 UA（旧值是 Chrome/152，不可能的存在）；改发 `X-Domain` / `X-Product` 与
  32 位 hex 请求 ID。行为任务若出现异常，`WB2_REPORT_LEGACY=1` 可回滚旧浏览器形态。
- **短 RPC 补四段 `Accept-Encoding`**（`gzip, compress, deflate, br`）并按响应头解压，
  解压发生在错误分类之前——否则压缩体被当文本会让限流/账号故障判据全部失效。
- **补 `Connection` 头**：chat / report / chat-busy 写 `keep-alive`，`/v3/config` 写 `close`。
- **出站头名逐名对齐官方拼写**（46 项）：修正 Go canonical 化造成的
  `Acp-Connection-Id`、`X-B3-Parentspanid` 等痕迹；六个特判头保持 canonical。
- **chat 流水行补 `rid` / `out` / `try` / `credit`**：此前 request_id 从未赋值，整段丢失，
  上游末帧 `usage.credit`（真实扣费）在流水里看不到。
- **登录 client 禁 h2 并加传输层重试**：半死 h2 流被复用时不再卡满 30s 超时
  （拿不到授权链接 / 登录已完成但检测不到）；只对「一个响应都没拿到」的失败重试。
- **6020 带 `retry_after` 时回 429 + `Retry-After`**：按上游给的通道级时长让客户端等待，
  不再用本地短退避反复撞队列。

### 新增

- **配置页分域编辑四项 base**：国内版 / 国际版的 chat 与 billing base 都能在面板改，
  不再需要停机改 `config.json`；`cn.billing_base` 同时补上了后端装配（此前填了不生效）。

### 面板修复

- **账号名过长时「国际版」标识不再消失**：标签不再参与 flex 收缩，名字超出走省略号。

## v1.23.0（2026-10-31）

### 新增

- **历史裁剪（`prompt.keep_recent_rounds`，默认 0 = 关）**：出站前只保留最近 N 轮对话，
  一轮 = 一条 user 消息及其后的 assistant/tool 回复，system 全留；裁剪点落在整轮边界，
  不会切出半个 tool 配对。长会话的输入 token 主要花在历史消息上，面板「配置 → 提示词」
  可改、保存即热生效。实测同一条 4 轮请求 prompt_tokens 958 → 38。
- **窗口用量调度（`pool.balance_window`，默认 `1h`，`0` 关停）**：按 (账号, 模型) 在本窗口
  内已消费的 token 反比降权（权重 `/= 1 + used/mean`，同成本层均值），把热点号打散，
  避免一个号烧到模型限额而同期其他号闲置。软降权——积分保底、账号优先级、账号占比这些
  硬语义不受影响；全员零用量时与旧行为一致。面板「配置 → 调度」可改、保存即热生效。
- **请求上下文查看（`logging.request_archive_context`，默认关）**：开启后「请求记录」点行
  弹窗显示当轮 system / messages 原文（16KB 预算，超长按最旧轮次收敛，始终是合法 JSON）。
  提示词是用户数据，默认不落盘，需要排查「上游为什么拒这条请求」时临时打开即可。
- **`/v1/models` 追加 models.dev 形状声明**：每条模型在原有字段之外追加 `modalities` /
  `limit` / `tool_call` / `reasoning` / `reasoning_options`，并给 magpie 方言的
  `supported_reasoning_levels`。只认这套词表的客户端（magpie 等）此前取不到看图与思考档位，
  只能退化成纯文本模型；没有数据源的字段（cost / attachment / knowledge 等）一律不写。

### 修复

- **联网搜索的 `web_search_result` 补必填字段**：Anthropic 官方 SDK 把
  `encrypted_content` 定为必填 string，此前只发 `type/url/title`，导致整条
  `web_search_tool_result` 块被判非法、联网搜索整次调用失败（AI SDK 报
  `AI_TypeValidationError: expected string, received undefined`）。现补 `encrypted_content`（空串，
  明文检索没有可回传的密文）与 `page_age: null`。
- **`X-No-*` 哨兵头改字符串 `true`**：`X-No-Authorization` / `X-No-User-Id` /
  `X-No-Enterprise-Id` / `X-No-Department-Info` 此前发 `1`，与官方桌面端真机报文不符。
- **国际版客户端版本对齐 5.9.4**：`WorkBuddy` 段与 `X-IDE-Version` 按国际分发包当前版本
  取值（此前仍是 5.8.4），UA 形态与真机一致。

## v1.22.3（2026-10-30）

### 修复

- **非流式请求的「调用方断开」不再记成上游故障**：前置 CDN 回源超时（EdgeOne 默认 15s）、
  客户端自身 timeout、用户点停止时，网关此前一律记 502 `upstream_parse`，把别人掐断算成
  上游解析失败。现按 499 + `interrupted` 记录，不往已断开的连接写响应体；上游真断
  （ctx 未取消）仍走原 502 分支。
- **账号任务列表里没有的任务不再请求上游**：`Model_chat_GLM5.2` / `Buddy_App_QQ` /
  `create_canvas` / `black_cat` 已从上游下架，此前每个账号每轮仍为它们查询 + 上报
  （26 个号合计每轮 100+ 次无效调用，也是软限流来源之一）。现按账号真实任务列表跳过，
  结果行仍显示「该账号没有此任务」；列表读失败时退回旧行为，不会误跳小程序专属任务。
- **并发打满名额时不再立刻 503**：某模型被 6004 局部锁定后，剩余账号的在途名额被占满时，
  请求会等一个空名额（轮询 50ms、上限 10s，与 14003 等待同一预算）再重试一次，而不是
  直接 `no_healthy_account`。名额始终不释放仍按 503 收敛，不会把请求挂死。

## v1.22.2（2026-10-30）

### 修复

- **Cloudflare 520/522/524 回源失败不再误罚全池**：这类错误是「网关 → 源站」一跳故障，
  与账号无关。此前按通用 5xx 喂连续失败计数，3 次即可把共用同一入口的健康号全部熔断 1 小时，
  且每个请求都会轮转 N 个号白撞。现识别为独立 `gateway_down`：零惩罚、不轮转，
  立即返回 `503 upstream_gateway_error` + `Retry-After: 30`。
- **网关错误页摘要化**：7KB CF HTML 不再进 `error.message` 与运行日志，改为
  `Cloudflare 520: origin returned an empty/invalid response host=… ray=…`；
  `ray` 优先取 `Cf-Ray` 响应头，便于对照 CF 支持与源站访问日志。
- **计费维护类调用**（签到 / 余额）对 `gateway_down` 保留有界重试（源站瞬时重启可自愈），
  chat 主链路仍 fail-fast 不重试。

## v1.22.1（2026-10-29）

### 修复

- **日志时间补年月日**：请求记录、运行日志、积分历史统一显示 `YYYY-MM-DD HH:MM:SS`，
  跨天记录不再需要靠猜（三处共用同一个格式化函数，避免格式漂移）。
- **用量时序图横轴标签重叠**：刻度标签先按估算文字宽度做最小间距过滤，首尾标签冲突时
  自动错行；桌面与窄屏两张图同步修复（数据点聚簇时「21:00 与 22:00」不再叠字）。

## v1.22.0（2026-10-29）

### 修复

- **聊天 429 按模型隔离**：普通 429 不再把整号停用（默认 600s、指数封顶 2h），只停「该账号 × 该模型」，
  同号其它模型照常可用；无模型上下文的调用（搜索 / 后台任务）自动回落账号级软冷却。
- **全冷却兜底不再绕过模型冷却**：6004 与手动模型停牌期间，兜底选号不会把该号重新捞回来再打一次必败请求。
- **自动任务撞 429 先等再试**：任务列表按 Retry-After（缺省 15s 递增、封顶 60s）重试 2 次，动作重发一次；
  重试用尽后窗口内快失败，不再让每个动作各自睡满等待、把后台作业卡住。

### 新增

- **CN Kimi 工具 schema 展开 `$ref`**：Kimi 不接受 `parameters` 里的 `$ref/$defs`，出站前自动内联；
  只对 `cn` + `kimi*` 生效，其余模型原字节透传，且不裁剪任何工具。
- **国际版签到改为「先查状态再领」**：读取 `checkin-activity-status`，仅 `active` 且当日未签才发 claim；
  活动未开启时零写请求。面板单号签到同步补上域门控并给出可读提示。
- **账号池行内备注**：每行可直接编辑本机备注；保存改为在现有映射上合并，避免只改一个号却清空其它备注。
- **账号池域筛选**：新增「全部 / 国内版 / 国际版」切换，保留原有按域分组展示。

## v1.21.9（2026-10-28）

### 修复

- **11-128 补齐第二层抢救「搬家」**：降级期不再直接整体替换成中性提示词（会丢掉客户端人设/项目约定），
  改为先把 system 原文搬进首条 user、原 system 位置放中性提示词——一个字符都不丢；搬不动
  （无 system 文本/多模态 parts/无 user）才退回整体替换。至此形成三层：拆句（结构）→ 搬家（保人格）→ 替换（兜底）。
- **对齐 WorkBuddy 5.9.3 客户端契约**：CN 客户端版本 `5.8.3`→`5.9.3`，内置 CLI `2.161.0`→`2.165.0`；
  CN Origin/Referer 统一改为 `https://www.workbuddy.cn`，覆盖 `headers.go`、`panel/login.go`、`loginsite`
  三处。5.9.3 真机 661 条带 Origin 请求零使用 codebuddy.cn（旧值属 CodeBuddy CLI 时代遗留）；
  billing/school 的 **API 主机**仍为 codebuddy.cn，那是接口域名，5.9.3 未变。

## v1.21.7（2026-10-28）

### 修复

- **快过期积分优先在会话粘性路径失效**：新会话哈希分配的候选只做 healthy/inFlight
  过滤，既没有「快过期硬优先」，也漏掉积分保底，导致加权随机 + 粘性下可能把收费模型
  分给触底号、快过期号只拿到 3 槽概率。现拆分两条口径：`StickyAssignableForModelRealm`
  （healthy + 保底 + 在途 + 快过期硬优先）只用于新会话分配；`WeightedAvailableUIDsForModelRealm`
  （加保底、不含硬优先）用于已有绑定校验，避免健康绑定号被硬优先踢掉导致会话抖动与前缀缓存击穿。
- **`expiringNow` 增加 `credits > 0` 校验**：0 余额号不再被判为「快过期」而优先选中，避免无谓的上游 402 与硬冷却。
- **工具 schema 的 enum 缺 `type` 时补推断类型**：Kimi 系对参数 schema 严格校验，只写 enum
  不写 type 会直接 400 `11133`；能无损推断才补（全串/全整数/含小数/全布尔），混合标量或含 null 保持原样。

### 新增

- **上游模型目录改版监控（watchdog，默认关）**：定期对网关 `modelList()` 取排序后 sha256 指纹，
  变化写日志；首轮只建基线，零新增上游调用。配置 `watchdog.enabled` / `watchdog.interval_seconds`（默认 3600）。
- **默认监听改为回环**：`Default()` 的 listen 从 `:7863` 改为 `127.0.0.1:7863`，避免空/弱 `api_key`
  与面板直接暴露公网；`docker-compose.yml` 显式 `WB2A_LISTEN=0.0.0.0:7863` 保证容器端口映射可用。

## v1.21.6（2026-10-28）

### 修复

- **DSH 客户端 400 `code=11-128`（Illegal API invocation from an unapproved channel）**：
  上游把 DSH 0.3.x 系统提示里说明「`@` 开头路径怎么解析」的那整段原文当作渠道特征，
  单发首句放行、多句连排即拦截，导致 DSH 的每次请求都被拒。现对该段做整段同义改写
  （`@` 路径语义全部保留：相对路径按 workspace 解析、结尾斜杠表示目录、其余按文件读、
  `@"..."` 用于含空格的路径），只改措辞让连续特征失配；同时保留「首句插词」兜底规则，
  覆盖措辞再次变化的情况。新旧两种线上措辞均已覆盖。

## v1.21.3（2026-10-26）

### 修复

- **运行日志「错误汇总」**：把日志环里的 WARN/ERR 按「账号 × 类型」聚合，按
  bad → warn → info（同级按次数降序）排序，附最近时刻与可悬停查看全文的样本，
  一眼看出是某个号在狂报错还是普遍性抖动。新增 `GET /panel/api/error_summary`。
- **添加账号站点顺序与文案对齐官方口径**：国内版 → 国际版 → 国际版（旧桌面端），
  并标注各站域名；说明补齐「国际版登录后自动完成注册地区、激活与试用额度领取」
  与「旧桌面端仅用于已注册在 workbuddy.ai 的老账号」。上一版把顺序改错并擅自发版，
  本版一并纠正。

## v1.21.1（2026-10-26）

### 变更

- **国内版对话主域切到 `www.workbuddy.cn`**：官方桌面端 `product.json` 的 endpoint 就是它，
  `copilot.tencent.com` 只是 `NetworkFailover` 里的备选入口，长期拿备选当主入口是可判别的
  形态差异；且 copilot 对海外出口 TLS 握手会直接复位。两条域实测 `/v3/config`、billing 汇总、
  对话空体返回一致；token 刷新路径也已验证同构（空 refreshToken 返回同样的 `code=10001`），
  不会因换域导致刷新失效。需要回退时在 `cn.chat_base` 填 `https://copilot.tencent.com`。
- **面板添加账号说明补齐域分工**：国内版对话 `www.workbuddy.cn`、登录 Origin `www.codebuddy.cn`、
  成长任务 `www.workbuddy.cn`，不再只标一个 `codebuddy.cn` 让人以为 `workbuddy.cn` 被去掉。

## v1.21.0（2026-10-26）

### 新增

- **授权链接二维码**：添加账号弹窗把授权链接渲染成二维码，手机/异地添加时不必再转发链接
  （IM 预览抓取、`&state=` 被截断的问题绕开）。二维码编码器补齐版本 6（上限 134 字节），
  链接超出容量时自动回退为只显示链接。
- **`server.shutdown_timeout`**：优雅关停窗口可配，默认 30s。长流式请求不再被旧的固定
  5 秒掐成连接重置；超时会打 WARN 说明在途请求被放弃。
- **用量落盘健康度**：`/panel/api/usage` 新增 `persist_last_error` 与 `persist_failures`，
  磁盘满/目录只读时能看出「已 N 轮没写成功」。

### 修复

- **手动全量任务防重入**：签到/旅行/活跃/保活/余额共用一把闸门，重复触发返回 409，
  不再因为双击跑两轮全量、把每号上游请求翻倍。
- **用量落盘失败不再丢数据**：写盘失败后恢复 dirty 标记，下个周期继续重试；此前失败即
  跳过后续每轮 flush，进程崩溃会丢掉一整个防抖周期。
- **签到已签判定窄化**：不再把 `code=400` 与裸 `checkin` 当成「已签到」，真实失败
  （参数缺失/风控/活动未开启）不会被静默吞掉；幂等码改用 `code=10001`。
- **登录轮询过期提示**：`login poll` 遇到非信封 4xx 明确提示 state 可能已过期、需重新
  获取授权链接；token 响应缺少 accessToken 单独报错，不再与「还没登录完」混为一谈。
- **账号状态迁移留痕**：禁用终态、连败降权、熔断触发各打一条 WARN（含原因、截止时刻、
  退避轮次），账号被移出候选集后能回溯发生了什么。

### 性能

- **请求归档查询文件级短路**：带时间区间的查询按文件名日期跳过无交集整档，不再解析
  整个归档目录（上限 100MB，且被面板轮询放大）。
- **粘性绑定冷启动恢复**：Upstash `LoadBinds` 由逐 key GET 改为 SCAN + 分批 MGET，
  往返次数从 N+1 收敛为常数次；恢复不完整会落 WARN 而不是静默截断。
- **模型目录短缓存**：`/panel/api/models` 增加 60 秒缓存（只缓存零错误响应），
  「重新获取」按钮带 `refresh=1` 强制重探。

## v1.20.3（2026-10-26）

### 修复

- **12153 计数不再丢失**：`NoteSessionDead` 递增、`ClearSessionDead` 清零都置脏落盘，
  避免重启后计数回退导致误杀刚自证的账号。
- **粘性 touch 改 CAS**：竞争窗口里不再复活已失败的账号、不再冲掉粘性跟随。
- **备注保存不再谎报成功**：浏览器存储写入失败时如实报错。
- **「积分与 token 按小时」表恢复渲染**：此前只有表头、永远空表。

### 安全

- **弱 api_key + 非回环监听启动告警**：默认密钥暴露到公网时第一时间提示。

### 其他

- 登录链路 `ClientVersion` 对齐官方 CLI 2.176.0（UA 与授权链接 version 参数同源）。

## v1.20.2（2026-10-25）

### 修复

- **6020「排队等待」不再被当成账号限流**：此前只把 6021「队列已满」判为渠道级排队，
  6020 会落进 429 兜底、单次即整号软冷却 600s，同号其它模型一并不可调度。现在两个
  业务码同判 `upstream_busy`（不罚号、不轮转，短等后重试）。
- **refresh token 失效不再等同账号不可用**：access token 仍未过期时上游对话依然可用
  （生产实测部分账号 refresh 恒回 12153、AT 还剩数十天、对话全 200）。此前发请求前的
  预刷新失败会**一次就永久禁用**该账号；现在继续用现有 AT 服务，保活与余额刷新也不再
  把这种号计入会话失效，AT 真正过期后仍按原语义处置。
- **模型锁因与解锁时刻归因**：`ModelBlockStatus.Reason` 改为绑定最早解封的那个账号
  （此前可能与 `Until` 来自不同账号）；模型级冷却 reason 保留上游原文，面板与
  `gateway_hint` 能直接看到「使用量已超出频率限制，将在 … 重置」。

### 改进

- **裸模型名落错域时给出可操作提示**：池里只有另一域账号时，`no_healthy_account` 的
  `gateway_hint` 改为 `model "x" is only available in the global realm; retry with "global:x"`，
  不再只让人去查永远健康的 `/status`。
- **周期任务人味化**：余额刷新与补领清扫的间隔在 ±15% 内稳定偏移（余额刷新 255~345s、
  清扫 765~1035s），余额刷新同时把各账号请求在窗口内摊开，消除「整点全池齐射」的机械
  节拍。`schedule.balance_refresh_jitter_permill` / `schedule.task_sweep_jitter_permill`
  默认 `150`（写 `0` 恢复固定间隔），面板「配置 → 排程」可直接改。
- **夜间任务参与上限**：`schedule.night_account_cap`（默认 `0` = 不限）>0 时夜猫子只让
  积分最高的前 N 个账号参加，其余号夜里静默；白天签到 / 旅行 / 成长仍全池参与。

## v1.20.1（2026-10-24）

### 文档

- 面板「出站 User-Agent」占位提示改为实际默认值：留空时按账号身份自动
  （CN `WorkBuddy/5.8.3`、global `workbuddy-ai/5.8.4`，CLI 段 `2.161.0`）。
  原提示写的 `CLI/2.63.2` 是历史遗留值，会让人误以为出站 UA 是另一套形态。
- README 清理过期版本标注（「当前版本」提示、历史 PR 合并记录、Go 版本、
  镜像 tag 示例），版本信息统一以 Releases 与本文档为准。

## v1.20.0（2026-10-24）

### 新增

- **三个登录站点**：面板「添加账号」与 `login.sh` 都支持国内站（`cn`）、官方国际站
  （`intl`，`www.codebuddy.ai`）、旧桌面端国际版（`workbuddy`，`www.workbuddy.ai`）。
  国际站登录后自动完成注册地区、激活与试用额度领取，并跳过 CN 签到。
  `login.sh` 新增 `--site=`，`--realm=global` 保留为兼容写法（映射到 workbuddy）。
- **国际域按凭据 `domain` 选主机**：`*.codebuddy.ai` 打 codebuddy.ai，
  `*.workbuddy.ai` 打 workbuddy.ai。两个国际域同后端，但 token 只在签发域可用；
  `global.chat_base` / `billing_base` 仍可手工覆盖。已有账号的凭据行为不变。

### 修复

- **模型级冷却完整对齐上游重置墙钟**：6004/6000 冷却不再被 `soft_rate_max`
  （默认 2h）截断。模型级冷却只停单个模型，按上游给的时刻恢复；账号级软冷却的
  封顶逻辑保持不变。
- **429 `code=6000` 按模型级限流处理**：仅当文案同时包含「切换其他模型」时放宽为
  模型级；不带该提示的 6000 仍按账号级处理，避免把整号受限误判成单模型限流。
- **`expiresAt` 毫秒自动归一**：导入官方 CLI 凭据（毫秒时间戳）时不再算出公元
  58800 年的到期时间，token 会正常刷新，不会在到期后静默全 401。
- **登录终态许可错误立即报错**：`12005`（席位满）/ `11212`（许可证过期）/
  `11216`（试用到期）直接把上游文案返回面板并停止轮询，不再空转到会话 TTL；
  `11217` / `12151` 继续轮询。
- **模型未调工具的正常收尾降为 INFO**：合法回合不再以 WARN 进入日志巡检。

### 变更

- 登录链路 UA 与授权链接 `version` 参数对齐官方 CLI `2.174.0`（仅登录链路；
  chat 侧 UA 仍按账号身份分档，不受影响）。

## v1.19.0（2026-10-24）

### 新增

- **按模型查询可用容量**：新增 `GET /v1/capacity?model=<cn:|global:>模型名`，返回
  该模型此刻可出票的账号数（`model_available_accounts`）与整池健康账号数
  （`available_accounts`）。纯本地台账、不打上游，供负载均衡/客户端判断某模型在
  本实例是否可服务；被 `models.hidden` 点名的模型恒报 0。鉴权与 `/status` 同口径。
- **保活临期窗口**：周期 token 保活不再每天对全部账号轮换 refresh token，只刷新
  剩余有效期不超过窗口（默认 7 天）的凭证；已过期/无到期时间的账号始终刷新。
  面板「全部保活」手动入口仍全量。上游对 refresh token 有反重放，减少无谓轮换
  同时降低风控暴露面。

### 修复

- **`reasoning_effort=off/none` 现在真的关闭思考**：此前 `off` 只是档位排序占位，
  会被降级管线抬成最弱正档，表现为「要求关闭思考却仍返回思维链」。DeepSeek 系
  改写为 `thinking.type=disabled` 并清除档位字段；其他模型清除非法档位值后透传。
- **网关 401 不再误杀健康账号**：refresh 失败时先分辨是「上游应用层明确判词」
  还是「边缘拦截/抖动」。只有明确判词（4xx 非 429、非 HTML 拦截页）才累计
  session dead；HTML 401/403、5xx、429、传输错误只软冷却。chat 与搜索两条路径
  同口径；刷新成功后仍 401 的降级凭证也不再计死。

### 配置

- `schedule.keepalive_refresh_window`（默认 `168h`）：周期保活的临期窗口，Go 时长
  格式；留空回落默认，非法或 `<=0` 启动报错。面板保存后热生效。

## v1.18.0（2026-10-23）

### 新增

- **运行日志持久化**：面板「运行日志」的 sys / task / chat 三频道同时写入
  `<state>/logs/panel-YYYY-MM-DD.jsonl`，进程启动时回填最近 500 行。此前只有
  内存环形缓冲，更新面板/重启后历史日志全部消失；现在重启与升级后仍可查看。
  保留策略与请求归档同口径：默认 7 天、总量 50 MiB，超出按最旧删除。
- **运行日志导出**：运行日志标题栏新增「导出」按钮与范围选择（今日 / 近三天 /
  7 天 / 全部），下载 ZIP（`panel-logs.ndjson` + `meta.json`）。导出前统一脱敏
  token / api_key / Bearer / 手机号；单次上限 200 MiB，超限返回 413 并提示缩短
  范围；同一时刻只允许一个导出任务。

### 配置

- `logging.panel_log_persist_enabled`（默认 `true`）：运行日志落盘开关
- `logging.panel_log_retention_days`（默认 `7`）：保留天数
- `logging.panel_log_max_mb`（默认 `50`）：落盘总量上限
- `logging.log_export_max_mb`（默认 `200`）：单次导出上限

## v1.17.8（2026-10-23）

### 修复

- **图片请求检测容错**：`hasImagePart` 改为逐条解析 `content`，字符串 / null 形态
  不再让整个请求体解析失败，避免另一条消息里的 `image_url` 被漏判（错误提示会因此
  误指向「纯文本请求」）。
- **14003 等待不再提前醒来**：等待时长由双向抖动（±25%）改为只向上浮动
  （0 ~ +25%）。此前抽到负向系数会在模型冷却未解除时醒来，把「每请求只等一次」
  的额度白花掉，客户端多等一轮后仍拿 503。
- **轮转耗尽也报 `model_busy`**：末端补一次模型阻塞快照。此前走轮转耗尽 / WAF
  止损路径时不经过选号失败分支，同一件「全池该模型繁忙」会退化成 429
  `rate_limit_exceeded` 且没有 Retry-After（`MaxRotate=1` 时必现）。
- **账号摊开按计划时刻遍历**：修正 uid 序下「前面的号计划更晚、把后面的号逐个堵住」
  导致的执行时刻塌缩（多个账号挤在同一秒跑完）。

## v1.17.7（2026-10-23）

### 修复

- **401 网关拒绝后的自愈**：上游网关（APISIX）在 token 被提前吊销时返回
  `401 Authorization Required` HTML，没有业务信封。此前这类响应归入通用 4xx：
  对话请求只换号、余额周期任务只打日志，既不会刷新 token，也不会标记账号失效，
  表现为「全部账号 401、只能人工重登」，且余额任务每 5 分钟无限空刷。
  现在单独分类为 `token_rejected`：对话与余额刷新各自**强制刷新一次**并用新
  token 重试同一账号；刷新失败才按连续 3 次会话失效软着陆禁用，单次 401 不杀号。
  搜索端点的 401 语义不唯一（可能是该号未开通搜索），只换号不累计会话失效。
- **企业切换会话不再阻断成长任务**：`token_source=enterprise_switch` 只记录本次
  授权走了企业切换流程，不代表账号处于企业上下文。成长任务门控改为只看
  `enterpriseId` 与静态 API Key，登录日志降为提示。修复微信扫码登录的个人号
  「成长任务无法执行」的问题。

## v1.17.6（2026-10-22）

### 安全

- 升级到 Go 1.27.3，修复 **CVE-2026-111943**（`crypto/x509` 对 8 个私钥外泄的
  eMudhra / emSign 中间 CA 取消信任）。验证时会拒绝包含这些中间证书的证书链，
  防止中间人攻击。`go.mod` 的 `go` 指令改为 `1.27.3`，Docker 构建镜像
  改为 `golang:1.27.3-alpine`，CI 通过 `go-version-file: go.mod` 自动使用 1.27.3。
  该过滤为硬编码、不可关闭，须重新编译才能生效。

## v1.17.5（2026-10-22）

### 修复

- 镜像构建失败：uTLS 依赖要求 Go ≥ 1.24，Dockerfile 构建镜像由 `golang:1.22-alpine`
  升级到 `golang:1.24-alpine`，修复 `go mod download` 退出码 1 导致的双架构镜像构建失败。

## v1.17.4（2026-10-22）

### 新增

- **出站 TLS 指纹对齐官方客户端**：18 个 cipher 顺序、12 个扩展顺序、9 项签名算法
  全部按真机抓包复刻，直连 HTTPS 走 uTLS 自定义 ClientHello。
  实测 `JA3=1a3153f314dc13e133dc71d113a81b16`、`JA4=t13d1812h1_5d04281c6031_ef7df7f74e48`，
  与官方业务 API 逐位一致；`WB2_TLS_FINGERPRINT=0` 可回退标准库。

### 变更

- 镜像仅在打 tag 时构建，日常合并到 main 不再触发双架构构建。
- Release 日志只保留面向用户的更新说明。

## v1.17.3（2026-10-22）

### 修复

- **出站标识整体全面对齐官方 UUID 形状**：养号/活动上报链路里发往上游的
  `conversationId`、`requestId`、`traceId`、`rootRequestId` 与自动化任务名此前
  带 `wb2api-` 前缀或「前缀 + 毫秒时间戳」形状，属于可被上游风控按固定串或
  ID 形状批量筛选的第三方特征。现在统一由 `internal/upstream/official_ids.go`
  生成官方形状标识：
  - `conversationId` / `requestId` → UUID 形状（与前端口 `randomUUID` 一致）
  - `traceId` → 32 位十六进制
  - 定时任务名 → 官方产品名，不再携带中转标识
- **桌面端 `X-Conversation-ID` / `X-Request-ID`**：去掉 `wb2api-conv-<纳秒>`
  前缀与纯纳秒数字，改为官方形状，桌面专家对话请求不再自报家门。
- **命中范围**（全部出站，均已替换）：`upstream/desktop.go`、`upstream/school.go`、
  `upstream/blackcat.go`、`panel/autotask.go`（14 处）、`scheduler/scheduler.go`、
  `scheduler/travel.go`。
- 明确保留**不出站**的同名标识：`chatcmpl-wb2api`（下游 SSE id）、`msg_wb2api_`、
  Redis 前缀、哈希盐、临时文件名与测试数据，避免误改影响协议兼容。

### 验证

- `go build ./...` 通过；`go test ./internal/upstream ./internal/scheduler ./internal/panel` 全绿。
- 出站 grep 复核：`internal/`、`cmd/` 内除注释与 import 路径外无 `wb2api` 出站字符串。