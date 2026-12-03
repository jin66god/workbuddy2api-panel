// Package headers 构造三类上游请求头（common / chat / billing / refresh）。
// 规则来自 docs/api-reference.md §0/§4/§6。
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

const (
	// defaultClientVersionCN 出站 WorkBuddy 客户端版本段（UA 的 `WorkBuddy/<ver>` 与
	// 白名单头组的 X-IDE-Version）。对齐 CN 官方桌面端 5.11.3
	// （2026-11-16 拆 5.11.3.43806934：package.json version / cli/product.json
	// genieVersion / Homebrew workbuddy-cn cask 三处一致）。
	// config upstream.client_version 可覆盖（空 = 内置默认，CN/global 共用覆盖值）。
	defaultClientVersionCN = "5.11.3"
	// defaultGlobalClientVersion 国际版官方客户端版本。两版发版节奏不同，共用一个值
	// 会让国际版号的 UA 对不上当前分发包。
	// 5.11.7 取值证据（2026-12-02 国际版真机抓包，339 条首方 flow 逐头比对）：
	// 真机 UA `WorkBuddy/5.11.7 workbuddy-ai/5.11.7 CLI/2.176.0`、X-IDE-Version 5.11.7；
	// 分发包 install-manifest.json 的 appVersion 与 cli/product.json 的 genieVersion
	// 同为 5.11.7。旧值 5.9.4 来自 2026-10-30 的旧包，已过期。
	defaultGlobalClientVersion = "5.11.7"
	// defaultClientVersion CN 口径别名：无账号上下文的调用与既有测试按 CN 取值，
	// 避免为了一个 realm 维度改动二十多处调用点。
	defaultClientVersion = defaultClientVersionCN

	// defaultCliVersionCN / defaultCliVersionGlobal 出站 UA 中 `CLI/<ver>` 段版本 =
	// 各分发包内置的 @genie/agent-cli，**随包走、不是一个全局值**。国内 5.11.3 与
	// 国际 5.11.7 两个分发包当前都带 2.176.0（国际真机 refresh 的 RPC UA 实测为
	// `workbuddy-ai/5.11.7 workbuddy-ai/5.11.7 CLI/2.176.0`）。
	// config upstream.cli_version 可覆盖（空 = 按 realm 取内置默认）。
	defaultCliVersionCN     = "2.176.0"
	defaultCliVersionGlobal = "2.176.0"
	// defaultCliVersion CN 口径别名（兼容既有调用与测试）。
	defaultCliVersion = defaultCliVersionCN

	// defaultClientIdentityPlatform / defaultClientIdentityProduct 桌面端
	// X-Client-* 三头里除版本段外的两段固定值：真机国内版全量样本恒为
	// windows / WorkBuddy（mac 包会是 macos；产品名取 product config 的
	// applicationName）。版本段不在这里，按账号 realm 走 clientVersionFor。
	defaultClientIdentityPlatform = "windows"
	defaultClientIdentityProduct  = "WorkBuddy"
	// defaultClientIdentityProductGlobal 国际版 X-Client-Product 段：打包期改写后的
	// 小写 slug `workbuddy-ai`（与 UA 第二段同源），不是驼峰 applicationName。
	defaultClientIdentityProductGlobal = "workbuddy-ai"

	// noClientIdentityEnv 关闭 X-Client-* 三头注入的逃生开关（见
	// injectClientIdentityHeaders）。默认不设 = 按 realm 注入。
	noClientIdentityEnv = "WB2_NO_CLIENT_IDENTITY"

	originRefererCN     = "https://www.workbuddy.cn"
	originRefererGlobal = "https://www.workbuddy.ai"
)

// originRefererFor 按账号 realm / domain 返回 Origin/Referer 基础域：
// global → 账号签发域（codebuddy.ai 或 workbuddy.ai，按 auth 文件 domain）；
// cn（含全局开关未开）→ https://www.workbuddy.cn。
func originRefererFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		if b := loginsite.BaseForDomain(a.DomainValue()); b != "" {
			return b
		}
		return originRefererGlobal
	}
	return originRefererCN
}

// clientVersion 生效的 WorkBuddy 客户端版本：Client.ClientVersion 非空则取之，
// 否则内置默认 defaultClientVersion（CN 口径，零回归兼容无账号上下文的调用）。
func (c *Client) clientVersion() string {
	if c != nil && c.ClientVersion != "" {
		return c.ClientVersion
	}
	return defaultClientVersion
}

// clientVersionFor 按账号 realm 返回生效的客户端版本：显式配置优先，否则
// global 用 5.9.4、CN 用 5.11.3（两版发版节奏不同）。
func (c *Client) clientVersionFor(a *auth.Auth) string {
	if c != nil && c.ClientVersion != "" {
		return c.ClientVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultGlobalClientVersion
	}
	return defaultClientVersion
}

// cliVersion 生效的 CLI 版本（CN 口径）：Client.CliVersion 非空则取之，否则内置
// 默认 defaultCliVersionCN。无账号上下文的调用用它，按 realm 分流见 cliVersionFor。
func (c *Client) cliVersion() string {
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	return defaultCliVersionCN
}

// cliVersionFor 按账号 realm 返回生效的 CLI 版本：显式配置优先，否则 global 用
// 2.176.0、CN 用 2.176.0（CLI 版本随分发包走；当前两个分发包内置同版）。
func (c *Client) cliVersionFor(a *auth.Auth) string {
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultCliVersionGlobal
	}
	return defaultCliVersionCN
}

// injectClientIdentityHeaders 注入桌面端新增的 X-Client-* 三头。
//
// **两侧都发，只有产品段按 realm 分叉**：国内 applicationName 是驼峰 `WorkBuddy`，
// 国际版是打包期改写后的小写 slug `workbuddy-ai`（与 UA 第二段同源）。
//
// 旧口径是「国际版一律不发」，理由建立在**版本**上——「国际版停在 5.9.4，app.asar
// 里没有 proxy-env2 的 registerOutboundHeaderProvider」。国际版升到 5.11.7 后该前提
// 消失：2026-12-02 国际版真机抓包 280/339 条带三头，取值恒为
// `5.11.7 / windows / workbuddy-ai`，覆盖 chat、/v3/config、/v2/report、refresh、
// billing、portal 全部 origin，与国内版的按 origin 注入行为一致。
//
// 覆盖范围：注入点在客户端共享 HTTP 层、按 origin 判定而非按路径，所以 RPC 族
// （chat / refresh / v3-config / console / report / billing）全带——这也是把它放在
// CommonHeaders 与 BillingHeaders 的原因（两处起头即覆盖全出站），其余独立起头的
// 请求（桌面端上报、v3 目录探测、活动上报）逐个挂载。
//
// X-Device-Token 不在这里补：它的取值只有客户端 Turing SDK 能产，网关侧没有等价
// 来源，凭空造一个反而更可疑；账号配了 device_token 时由 injectDeviceToken 在它
// 自己的调用点注入。
func (c *Client) injectClientIdentityHeaders(req *http.Request, a *auth.Auth) {
	// nil 账号（匿名探测 / 无 realm 语义的调用）不发：没有 realm 就取不出产品段。
	if a == nil {
		return
	}
	// 逃生开关：头集一旦被上游按新形态判定为异常，可以用 WB2_NO_CLIENT_IDENTITY=1
	// 整体退回「只对齐版本号、不发这三头」的旧形态，不必回滚二进制。
	if os.Getenv(noClientIdentityEnv) == "1" {
		return
	}
	req.Header.Set("X-Client-Version", c.clientVersionFor(a))
	req.Header.Set("X-Client-Platform", defaultClientIdentityPlatform)
	req.Header.Set("X-Client-Product", clientIdentityProductFor(a))
}

// clientIdentityProductFor X-Client-Product 取值：国际版取小写 slug，其余（含 nil
// 账号的国内默认形态）取驼峰 productName。
func clientIdentityProductFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return defaultClientIdentityProductGlobal
	}
	return defaultClientIdentityProduct
}

// dropClientIdentityHeaders 撤掉 injectClientIdentityHeaders 注入的三头，供
// **小程序口径**的请求使用（tasks.go 的 growthJSONMP / ClaimRewardMP）。
//
// 为什么必须撤：这三个头来自桌面端共享 HTTP 层，小程序那条链路根本不存在这一层。
// mp 路径都是先 BillingHeaders（CN 号会打上三头）再覆盖
// X-Client-Platform: miniprogram，不撤就会发出 `5.11.3 / miniprogram / WorkBuddy`
// ——桌面端不会说 miniprogram，小程序也不会自报 5.11.3 与 WorkBuddy（真机小程序是
// workbuddy-mp 那一族），是个谁都不像的第四种组合。
func (c *Client) dropClientIdentityHeaders(req *http.Request) {
	req.Header.Del("X-Client-Version")
	req.Header.Del("X-Client-Platform")
	req.Header.Del("X-Client-Product")
}

// defaultWorkBuddyUAFor 组装默认客户端出站 UA（官方桌面端 RestOperations 层形状）：
// `WorkBuddy/<clientVersion> <platform>/<clientVersion> CLI/<cliVersion>`。
//
// 品牌段按 realm 切换（2026-10-20 双版本真机抓包，同机同代理）：
//   - CN 5.11.3：`WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0`（驼峰原样）；
//   - global 5.9.4：`workbuddy-ai/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0`（小写连字符，
//     来自归档时 productName 的 slug 化）。
//
// 两版规则不同：曾把 global 写成 `WorkBuddy AI`（旧逆向证据）或把 CN 也套成 slug，
// 都与当前分发包不符，是上游「非官方客户端」判定的候选指纹。
func (c *Client) defaultWorkBuddyUAFor(a *auth.Auth) string {
	ver := c.clientVersionFor(a)
	cli := c.cliVersionFor(a)
	if a != nil && a.IsGlobal() {
		return "workbuddy-ai/" + ver + " workbuddy-ai/" + ver + " CLI/" + cli
	}
	return "WorkBuddy/" + ver + " WorkBuddy/" + ver + " CLI/" + cli
}

// defaultWorkBuddyUA 返回 CN 形态的默认 UA（默认账号形态即 CN，零回归兼容既有调用/测试）。
func (c *Client) defaultWorkBuddyUA() string {
	return c.defaultWorkBuddyUAFor(nil)
}

// userAgent 返回当前出站 UA（客户端出站路径：chat/refresh/FetchModels）。
// 优先级：Client.UserAgent（config user_agent）显式覆盖 > 按账号 realm 的默认 WorkBuddy 三段式。
// 显式覆盖兼容既有覆盖逻辑：用户配了即以用户值为准（自定义品牌/版本），
// 未配则走官方桌面端默认形态（global 换 `WorkBuddy AI` 平台段）。
func (c *Client) userAgent(a *auth.Auth) string {
	if c != nil && c.UserAgent != "" {
		return c.UserAgent
	}
	return c.defaultWorkBuddyUAFor(a)
}

// billingUA 白名单类（billing/checkin/banner）出站 UA：单段 `WorkBuddy/<clientVersion>`
// （官方 banner 显式覆写形态，不带 CLI 段）。默认生效（伪造官方桌面端指纹）；
// 显式 client_name="SaaS" 才不设 UA（还原旧行为，Go 默认 UA）。
func (c *Client) billingUA(a *auth.Auth) string {
	if c == nil || c.attributionClientName() == "SaaS" {
		return ""
	}
	return "WorkBuddy/" + c.clientVersionFor(a)
}

// resolveDeviceToken 解析本次请求的 X-Device-Token 取值。
// 优先级：auth.Auth.DeviceToken（每号）> Client.DeviceToken（config 全局）> 文件兜底。
// 三者皆空/读失败则返回空串（调用方不注入该头，优雅降级）。
func (c *Client) resolveDeviceToken(a *auth.Auth) string {
	if a != nil && a.DeviceToken != "" {
		return a.DeviceToken
	}
	if c != nil && c.DeviceToken != "" {
		return c.DeviceToken
	}
	if c != nil && c.DeviceTokenFile != "" {
		return readDeviceTokenFile(c.DeviceTokenFile)
	}
	return ""
}

// injectDeviceToken 在 req 注入 X-Device-Token 头（仅当取到非空 token）。
func (c *Client) injectDeviceToken(req *http.Request, a *auth.Auth) {
	if tok := c.resolveDeviceToken(a); tok != "" {
		req.Header.Set("X-Device-Token", tok)
	}
}

// deriveAccountStableID 按 uid + 用途盐稳定派生 36 hex 设备/会话标识。
// 跨重启稳定（固定盐 "wb2a:"，不随进程换——这是与 session 包派生盐的本质差异：
// 那是会话键维度的进程级随机盐，重启换新；本函数是账号维度，必须跨重启恒定）、
// 账号间互异（uid 不同则不同）、同 uid 同用途恒同值（幂等）。用 sha256 与项目
// 既有派生（session/ids.go、cache_key.go）保持一致；截 36 hex 提供更长熵。
//
// 两个用途：
//   - purpose="machine" → X-Machine-ID（设备级，跨会话稳定）
//   - purpose="session" → X-Session-ID（账号固定会话，跨重启稳定）
//
// 与 injectDeviceToken 的 X-Device-Token 并存不冲突：那是登录时上游签发的
// 真实设备令牌（有则发，权威）；本对头是「每账号一台固定虚拟设备」的稳定指纹，
// 防多号被上游按设备指纹缺失/漂移关联风控。两者是不同头族，官方桌面端都发。
func deriveAccountStableID(uid, purpose string) string {
	sum := sha256.Sum256([]byte("wb2a:" + purpose + ":" + uid))
	return hex.EncodeToString(sum[:18]) // 36 hex chars
}

// injectAccountStableHeaders 在 req 注入 X-Machine-ID / X-Session-ID：按 uid 稳定
// 派生，跨重启固定、账号间互异。uid 为空时不注入（匿名请求无设备标识，上游不要求）。
func (c *Client) injectAccountStableHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || a.UID == "" {
		return
	}
	req.Header.Set("X-Machine-ID", deriveAccountStableID(a.UID, "machine"))
	req.Header.Set("X-Session-ID", deriveAccountStableID(a.UID, "session"))
}

// CommonHeaders 设置所有 API 共享的请求头。
func (c *Client) CommonHeaders(req *http.Request, a *auth.Auth) {
	req.Header.Set("Content-Type", "application/json")
	// Accept 非流式默认 application/json（D6：去掉宽松的 text/plain, */*）。
	// chat 流式路径在 ChatHeaders 覆盖为 event-stream。
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	origin := originRefererFor(a)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("User-Agent", c.userAgent(a))
	// X-Client-*：桌面端共享 HTTP 层按 origin 注入的身份三头（按 realm 隔离，
	// 国际版不发）。放在 CommonHeaders 是因为 chat / refresh / v3-config / console
	// 各族都从这里起头，一处覆盖 RPC 层全部路径。
	c.injectClientIdentityHeaders(req, a)
	// X-CodeBuddy-Request: 1（官方客户端风控闸门头，所有 API 请求必带，D1）。
	req.Header.Set("X-CodeBuddy-Request", "1")
	// Accept-Language 按 realm 切（D5）：CN zh-CN，global en-US。官方客户端按账号域
	// 发对应语言标识，对齐避免上游风控按语言缺失误判。
	req.Header.Set("Accept-Language", acceptLanguageFor(a))
	// X-Machine-ID / X-Session-ID：按 uid 稳定派生的账号级设备头（见
	// injectAccountStableHeaders）。注入在 CommonHeaders——chat 经 ChatHeaders
	// 叠加 CommonHeaders 天然继承；billing 域另行注入，全出站覆盖。
	c.injectAccountStableHeaders(req, a)
}

// acceptLanguageFor 按账号 realm 返回 Accept-Language：global → en-US，cn → zh-CN。
func acceptLanguageFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "en-US"
	}
	return "zh-CN"
}

// injectCodeBuddyRequest 在 req 注入 X-CodeBuddy-Request: 1。
// billing 域未走 CommonHeaders，单独注入保证全出站覆盖（D1）。
func (c *Client) injectCodeBuddyRequest(req *http.Request) {
	req.Header.Set("X-CodeBuddy-Request", "1")
}

// ChatMeta 一次 chat 出站的会话头族元数据（issue #35：后台按 X-Conversation-Request-ID
// 聚合请求，官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID）。
// handler 在轮转循环外生成 conversationID / conversationRequestID，循环内每次出站
// 复用同值；TraceID 透传入站值（空 = 回落 conversationRequestID）。
// messageID（消息级，每条独立）由 ChatHeaders 内部生成，无需外部可见。
type ChatMeta struct {
	ConversationID        string // X-Conversation-ID：透传入站值，空则生成请求级兜底
	ConversationRequestID string // X-Conversation-Request-ID / X-Root-Request-ID：聚合主键，必发
	// ConvSource 粘性会话键（调用方的 bindKey）：链路 trace / 父 span 的派生源。
	// 同会话恒定、跨会话与跨账号互不相同；空则退回 ConversationID，再空则随机。
	ConvSource string
	TraceID    string // X-Trace-ID：入站透传值优先；空则按 (uid, 会话源) 派生
	// HeaderBudget 本次尝试「等到响应头」的预算上限（0 = 不额外约束，仍受
	// ResponseHeaderTimeout 约束）。网关按客户端剩余 deadline 收敛后传入，
	// 避免客户端只剩几秒时还按 120s 硬等——那样用户只会拿到无信息量的 499。
	// 只约束**响应头之前**：Do 返回后立刻停表，正文/长生成不受影响。
	HeaderBudget time.Duration
}

// ChatHeaders 在 common 之上加 chat 专属的账号头。
// 缺省字段用 X-No-* 约定（与 CodeBuddy 官方 CLI 一致）。
// clientIP 为本次请求的客户端 IP（按参数传递，不读共享字段——避免并发串扰）；
// PassthroughIP=false 或 clientIP 为空时不注入 IP 头。
// meta 为会话头族元数据（纯新增，不改既有头），见 injectConversationHeaders。
func (c *Client) ChatHeaders(req *http.Request, a *auth.Auth, clientIP string, meta ChatMeta) {
	c.CommonHeaders(req, a)
	// chat 流式 Accept 覆盖 CommonHeaders 的非流式默认（D6）。
	req.Header.Set("Accept", "application/json, text/event-stream")
	// AccessToken 加锁快照：keepalive 定时刷新会在 a.mu 内改写它，锁外直读构成数据竞争
	// （见 auth.AccessTokenValue 注释）。
	if at := a.AccessTokenValue(); at != "" {
		req.Header.Set("Authorization", "Bearer "+at)
		// 静态 API Key 账号：官方 CLI 两个头都发（Authorization 与 X-API-Key 任一
		// 均可鉴权），双头对齐官方形态，避免只看 X-API-Key 的边缘网关判定缺头。
		if a.IsAPIKey() {
			req.Header.Set("X-API-Key", at)
		}
	} else {
		req.Header.Set("X-No-Authorization", "true")
	}
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	} else {
		req.Header.Set("X-No-User-Id", "true")
	}
	// 安全红线：绝不在 chat 请求里携带 X-Refresh-Token。
	// 企业与域头按 realm 分发：CN 走既有分支（EnterpriseID/Domain 原样透传，缺省 X-No-*）；
	// global 账号由 injectGlobalChatHeaders 统一覆写为国际客户端形态
	// （X-No-Enterprise-Id=1 声明无企业 + X-Domain=www.workbuddy.ai 声明国际版域），
	// 且不回退 X-Domain 到登录会话原值——对齐 intl 项目出站头。
	if a != nil && !a.IsGlobal() {
		if a.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		} else {
			req.Header.Set("X-No-Enterprise-Id", "true")
		}
		if d := a.DomainValue(); d != "" {
			req.Header.Set("X-Domain", d)
		} else {
			req.Header.Set("X-No-Department-Info", "true")
		}
	} else {
		c.injectGlobalChatHeaders(req, a)
	}
	// 用量归属头：默认伪造 WorkBuddy 桌面端指纹（client_name="SaaS" 还原旧行为）。
	c.injectAttribution(req, a)
	// 客户端 IP 透传（仅 PassthroughIP=true 且本次请求带 IP）。
	c.injectClientIP(req, clientIP)
	// 设备风控头：auth 每号 > config 全局 > 文件兜底；空则不注入。
	c.injectDeviceToken(req, a)
	// 会话头族（对话/请求/消息/B3 链路），见 injectConversationHeaders。
	uid := ""
	if a != nil {
		uid = a.UID
	}
	c.injectConversationHeaders(req, meta, uid)
}

// injectGlobalChatHeaders global 账号（无企业 ID）的 chat 专属声明头，对齐 intl 项目
// （ANALYSIS-global-chat-solutions.md）：
//   - X-No-Enterprise-Id: 1  个人账号无企业 ID，显式声明（避免上游按缺省/可疑判定）
//   - X-Domain: www.workbuddy.ai  显式声明国际版域（与 Origin/Referer 同域）
//   - X-Private-Data: true  官方客户端 chat 必发（2026-10-20 真机抓包）
//
// 仅 global realm 注入；CN 账号走既有 X-No-Department-Info 等分支，零回归。
func (c *Client) injectGlobalChatHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || !a.IsGlobal() {
		return
	}
	req.Header.Set("X-No-Enterprise-Id", "true")
	req.Header.Set("X-Domain", "www.workbuddy.ai")
	req.Header.Set("X-Private-Data", "true")
}

// injectConversationHeaders 注入官方客户端会话头族（issue #35 后台聚合）。
// 头族分四层，各司其职：
//   - X-Conversation-ID：优先透传调用方的会话 ID；缺失时生成请求级兜底。
//     国际版渠道校验要求三个 X-Conversation-* 头齐全，缺任一个会报
//     400 code=11128 "conversation id missing"（issue #187 / #188）。
//   - X-Conversation-Request-ID：**对话轮级聚合主键**，必发。一次 user send 内的
//     所有 tool call/重试/换号/降级复用同一个 → 后台按它聚合成一条（不再碎片化）。
//   - X-Conversation-Message-ID = X-Request-ID：消息级，每条独立（32 位 hex）。
//   - X-Root-Request-ID：= conversationRequestID（根请求追踪）。
//   - X-Trace-ID：入站透传优先；否则按 (uid, 会话源) 派生 32 hex，**同会话恒定**。
//   - X-B3-TraceId / X-B3-SpanId / X-B3-ParentSpanId / X-B3-Sampled：链路族。B3 规范
//     只认 16/32 hex TraceId 与 16 hex SpanId；trace 跟随 X-Trace-ID，父 span 同会话
//     恒定、span 每次调用新值（见 sessionTraceID / sessionParentSpanID）。
func (c *Client) injectConversationHeaders(req *http.Request, meta ChatMeta, uid string) {
	convReqID := meta.ConversationRequestID
	if convReqID == "" {
		// 零值 meta（直接调 ChatHeaders 的调用方/测试）也要保证聚合主键必发：
		// 本级补一个 32 hex，调用方（handler）已生成稳定的不走到这里。
		convReqID = session.NewMessageID()
	}
	messageID := session.NewMessageID()
	conversationID := meta.ConversationID
	if conversationID == "" {
		conversationID = session.NewMessageID()
	}
	req.Header.Set("X-Conversation-ID", conversationID)
	req.Header.Set("X-Conversation-Request-ID", convReqID)
	req.Header.Set("X-Conversation-Message-ID", messageID)
	req.Header.Set("X-Request-ID", messageID)
	req.Header.Set("X-Root-Request-ID", convReqID)
	// convSrc 网关的粘性会话键：会话级稳定值的唯一来源。
	convSrc := conversationSource(meta)
	// X-Trace-ID 与 request id **互不回落**：真机 X-Trace-ID 恒为一条独立 32 hex，
	// 与 X-Conversation-Request-ID（时间有序 ID）从无相等；空则回落它会让两族头
	// 恒等，是「网关自造」的可见痕迹。
	// 2026-12-02 真机抓包（11 条 chat flow 跨 2 个会话）进一步确认：**trace 与父 span
	// 都是会话级常量，只有 span 每次调用新值**。此前每请求新造 trace，等于把同一条
	// 用户链路在上游拆成 N 条互不相干的链路。
	traceID := effectiveTraceID(uid, meta)
	req.Header.Set("X-Trace-ID", traceID)
	b3Trace := traceID
	if !validTraceID(b3Trace) {
		b3Trace = messageID // 入站透传值非法（含横线/超长/非 hex）→ 回落恒 32 hex
	}
	req.Header.Set("X-B3-TraceId", b3Trace)
	// SpanId 每次调用独立随机：真机同会话内逐次变化，且与 trace/request 无关系。
	req.Header.Set("X-B3-SpanId", session.NewMessageID()[:16])
	// ParentSpanId 同会话恒定：真机挂在会话上下文上（auxiliary 与 main 混发也共用）。
	if convSrc != "" {
		req.Header.Set("X-B3-ParentSpanId", sessionParentSpanID(uid, convSrc))
	} else {
		// 无会话源（零值 meta / 面板任务）：没有「会话」可挂，退回独立随机值。
		req.Header.Set("X-B3-ParentSpanId", session.NewMessageID()[:16])
	}
	req.Header.Set("X-B3-Sampled", "1")
}

// conversationSource 本次请求的会话派生源：粘性会话键优先，其次入站会话 ID。
func conversationSource(meta ChatMeta) string {
	if meta.ConvSource != "" {
		return meta.ConvSource
	}
	return meta.ConversationID
}

// sessionTraceID 按 (账号, 会话源) 派生 32 hex 的链路 trace：同会话恒定。
//
// 盐与其它派生（缓存键 / 会话 ID）分开，值互不相同——真机 trace、acp、会话 ID 三族
// 从无相等；带 uid 段保证同一客户端会话打在不同账号上不共用同一条链路。
func sessionTraceID(uid, convSource string) string {
	sum := sha256.Sum256([]byte("wb2a:trace:" + uid + ":" + convSource))
	return hex.EncodeToString(sum[:16])
}

// sessionParentSpanID 按同样口径派生 16 hex 的父 span（同会话恒定，跨调用不变）。
func sessionParentSpanID(uid, convSource string) string {
	sum := sha256.Sum256([]byte("wb2a:pspan:" + uid + ":" + convSource))
	return hex.EncodeToString(sum[:8])
}

// effectiveTraceID 本次出站链路 trace 的生效值：入站透传优先（客户端自己给了就尊重），
// 否则按会话源派生，无会话源（零值 meta）时随机。
func effectiveTraceID(uid string, meta ChatMeta) string {
	if meta.TraceID != "" {
		return meta.TraceID
	}
	if src := conversationSource(meta); src != "" {
		return sessionTraceID(uid, src)
	}
	return session.NewMessageID()
}

// validTraceID 判断 B3 TraceId 是否合法：16 或 32 位 hex（大小写均可）。
// 官方客户端生成的 conversationRequestId 是 32 位 hex（UUID 去横线），入站透传值
// 可能是任意形状（含横线/超长/非 hex），直接塞进 B3 头会破坏链路关联（issue #35）。
func validTraceID(s string) bool {
	if len(s) != 16 && len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

// attributionClientName 生效的用量归属名：ClientName 非空取之；
// 空默认 "WorkBuddy"（伪造官方桌面端指纹；显式配 "SaaS" 可还原旧行为）。
func (c *Client) attributionClientName() string {
	if c != nil && c.ClientName != "" {
		return c.ClientName
	}
	return "WorkBuddy"
}

// injectAttribution 注入用量归属头（X-Agent-Purpose / X-IDE-* / X-Product）。
// 仅在 chat/completions 路径生效（ChatHeaders 调用）。
//
// 默认（ClientName 空）即对齐官方 WorkBuddy 桌面端指纹：X-Agent-Purpose="conversation"
// + X-IDE-Name/Type/Product="WorkBuddy" + X-IDE-Version=client_version，上游用量归因
// 不再出现 client/agentPurpose 为空的「网关特征」。显式 ClientName="SaaS" 还原旧行为
// （仅 X-Product="SaaS"，不设 X-IDE-*）；配其他值则四头跟随该值。
func (c *Client) injectAttribution(req *http.Request, a *auth.Auth) {
	name := c.attributionClientName()
	if name == "SaaS" {
		req.Header.Set("X-Product", "SaaS")
		return
	}
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-IDE-Name", name)
	req.Header.Set("X-IDE-Type", name)
	req.Header.Set("X-IDE-Version", c.clientVersionFor(a))
	req.Header.Set("X-Product", name)
}

// injectClientIP 在 PassthroughIP 开启时把 clientIP 参数透传给上游（三等价头）。
func (c *Client) injectClientIP(req *http.Request, clientIP string) {
	if c == nil || !c.PassthroughIP || clientIP == "" {
		return
	}
	req.Header.Set("X-Forwarded-For", clientIP)
	req.Header.Set("X-Real-IP", clientIP)
	req.Header.Set("X-Client-IP", clientIP)
}

// ExtractClientIP 从入站请求提取客户端 IP 首段（X-Forwarded-For 首段，回落 X-Real-IP）。
func ExtractClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		for i := 0; i < len(xff); i++ {
			if xff[i] == ',' {
				return strings.TrimSpace(xff[:i])
			}
		}
		return strings.TrimSpace(xff)
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		return real
	}
	return ""
}

// BillingHeaders billing 接口请求头。
// UA 语义：默认**不设置**（保持现状，Go 客户端自带默认 UA）；仅当显式配置
// c.UserAgent 非空才覆盖——避免默认路径给 billing 引入新的 UA 指纹。
func (c *Client) BillingHeaders(req *http.Request, a *auth.Auth) {
	// AccessToken 加锁快照（同 ChatHeaders：keepalive 可在 a.mu 内改写）。
	req.Header.Set("Authorization", "Bearer "+a.AccessTokenValue())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	c.injectCodeBuddyRequest(req)
	// Accept-Language 按 realm 切（D5，billing 域未走 CommonHeaders，单独注入）。
	req.Header.Set("Accept-Language", acceptLanguageFor(a))
	if c != nil && c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	} else if ua := c.billingUA(a); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	}
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		req.Header.Set("X-Tenant-Id", a.EnterpriseID)
	}
	if d := a.DomainValue(); d != "" {
		req.Header.Set("X-Domain", d)
	}
	// 设备风控头：billing 域（report/travel/balance/checkin）同样注入。
	c.injectDeviceToken(req, a)
	// X-Client-* 身份头：billing 域真机同样带，与 RPC 层同口径按 realm 隔离。
	c.injectClientIdentityHeaders(req, a)
}

// RefreshHeaders refresh 端点专属头（X-Refresh-Token 只允许出现在这里）。
func (c *Client) RefreshHeaders(req *http.Request, a *auth.Auth) {
	c.CommonHeaders(req, a)
	req.Header.Set("X-Refresh-Token", a.RefreshToken)
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
	}
	// X-Auth-Refresh-Source 对齐官方客户端 refresh 渠道标识 "plugin"（D3）。
	req.Header.Set("X-Auth-Refresh-Source", "plugin")
}
