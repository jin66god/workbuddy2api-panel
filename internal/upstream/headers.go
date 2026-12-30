// Package headers 构造三类上游请求头（common / chat / billing / refresh）。
//
// 头集的事实来源是真机抓包导出（testdata/official_*_head.txt），不是推理：
// 客户端发什么就发什么——多一个头同样是指纹。headers_official_fixture_test.go
// 用那几份样本逐名比对本文件产出的头集。
package upstream

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

const (
	// defaultClientVersionCN 出站 WorkBuddy 客户端版本段（UA 的 `WorkBuddy/<ver>` 与
	// 白名单头组的 X-IDE-Version）。对齐 CN 官方桌面端 5.13.2（内置 CLI 2.185.0）。
	// config upstream.client_version 可覆盖（空 = 内置默认，CN/global 共用覆盖值）。
	defaultClientVersionCN = "5.13.2"
	// defaultGlobalClientVersion 国际版官方客户端版本。两版发版节奏不同，共用一个值
	// 会让国际版号的 UA 对不上当前分发包。
	// 5.12.5 取值证据（国际版安装包 cli/product.json：genieVersion 5.12.5、内置 CLI
	// 仍为 2.185.0）。
	defaultGlobalClientVersion = "5.13.4"
	// defaultClientVersion CN 口径别名：无账号上下文的调用与既有测试按 CN 取值，
	// 避免为了一个 realm 维度改动二十多处调用点。
	defaultClientVersion = defaultClientVersionCN

	// defaultCliVersionCN / defaultCliVersionGlobal 出站 UA 中 `CLI/<ver>` 段版本 =
	// 各分发包内置的 @genie/agent-cli，**随包走、不是一个全局值**：CN 5.13.1 带 2.185.0，
	// GL 5.12.5 带 2.181.0。
	// config upstream.cli_version 可覆盖（空 = 按 realm 取内置默认）。
	defaultCliVersionCN     = "2.185.0"
	defaultCliVersionGlobal = "2.185.0"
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

	// 官方 chat 出站的自报 SDK / agent 段常量（真机样本 official_chat_head.txt 逐字）。
	// 这些是 openai-node SDK 自动加的 x-stainless-* 头与业务语义头；网关是 Go 实现，
	// 没有对应运行时，按真机值固定。客户端 node / SDK 升级时这几个常量要跟着更新。
	clientArch    = "x64"
	clientOS      = "Windows"
	clientLang    = "js"
	clientRuntime = "node"
	clientNodeVer = "v22.21.1"
	clientSDKVer  = "7.39.0"

	agentTypeMain      = "main"
	agentTypeAuxiliary = "auxiliary"
	agentIntentCraft   = "craft"
	agentRuntimeLocal  = "local-agent"

	// agentCoreValue / featureModuleValue 5.13.x CLI 的 ModelProvider 给每条模型请求
	// 无条件写的两个头：X-Agent-Core 恒 "agent-cli"；X-Feature-Module 按场景
	// main → "local-task"，auxiliary → 空串。
	agentCoreValue         = "agent-cli"
	featureModuleValue     = ""
	featureModuleLocalTask = "local-task"

	// 国内 5.3.8 老客户端形状（beta 对照开关）：5.3.8 的 UA 没有 CLI/ 段，
	// 内置 openai-node SDK 版本为 6.25.0（5.13.x 是 7.39.0）。
	legacyCNVersion = "5.3.8"
	legacyCNSDKVer  = "6.25.0"
)

// AgentTypeMain / AgentTypeAuxiliary 供 ChatMeta.AgentType 使用：空串等价 main；
// 网关自发/辅助调用（面板任务、夜猫子、摘要）填 auxiliary。
const (
	AgentTypeMain      = agentTypeMain
	AgentTypeAuxiliary = agentTypeAuxiliary
)

// originRefererFor 按账号 realm / domain 返回 Origin/Referer 基础域：
// global → 账号签发域（codebuddy.ai 或 workbuddy.ai，按 auth 文件 domain）；
// cn（含全局开关未开）→ https://www.workbuddy.cn。
//
// **仅给需要浏览器语义的调用方**（活动上报 / web 层）。桌面端 RPC 层
// （refresh / v3-config / chat / busy / report）真机一律不带 Origin/Referer，
// CommonHeaders 不再注入它们。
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
// global 按 5.13.4、CN 按 5.13.2（按 realm 各取各的常量）。
func (c *Client) clientVersionFor(a *auth.Auth) string {
	if c != nil && c.ClientVersion != "" {
		return c.ClientVersion
	}
	if c.legacyCN(a) {
		return legacyCNVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultGlobalClientVersion
	}
	return defaultClientVersion
}

// legacyCNMode 进程级国内 5.3.8 老客户端形状开关（beta 对照，见 SetLegacyCN）。
var legacyCNMode atomic.Bool

// SetLegacyCN 打开/关闭国内 5.3.8 老客户端形状（beta 对照开关，只影响 CN）。
// 桌面端指纹三元组（desktopTriple）没有 Client 接收者，靠这个进程级开关联动。
func SetLegacyCN(on bool) { legacyCNMode.Store(on) }

// legacyCN 是否走国内 5.3.8 老客户端形状（beta 对照开关，只影响 CN）。
func (c *Client) legacyCN(a *auth.Auth) bool {
	if a != nil && a.IsGlobal() {
		return false
	}
	return legacyCNMode.Load() || (c != nil && c.LegacyCN)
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
// 2.185.0、CN 用 2.185.0（CLI 版本随分发包走）。
func (c *Client) cliVersionFor(a *auth.Auth) string {
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultCliVersionGlobal
	}
	return defaultCliVersionCN
}

// cliVersionForRealm 与 cliVersion 同口径，但按 realm 串取（prepareBody 手上只有 realm）。
func (c *Client) cliVersionForRealm(realm string) string {
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	if realmKey(realm) == "global" {
		return defaultCliVersionGlobal
	}
	return defaultCliVersionCN
}

// injectClientIdentityHeaders 注入桌面端新增的 X-Client-* 三头。
//
// **两侧都发，只有产品段按 realm 分叉**：国内 applicationName 是驼峰 `WorkBuddy`，
// 国际版是打包期改写后的小写 slug `workbuddy-ai`（与 UA 第二段同源）。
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
	// 国内 5.3.8 老客户端形状：5.3.8 没有 X-Client-* 三头。
	if c.legacyCN(a) {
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

// uaBrandFor 出站 UA 的品牌段：CN 驼峰 `WorkBuddy`，国际版打包期 slug `workbuddy-ai`。
func uaBrandFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "workbuddy-ai"
	}
	return "WorkBuddy"
}

// defaultWorkBuddyUAFor 组装 chat 链路的默认 UA（OpenAI SDK 的 buildUserAgent 形态）：
// `WorkBuddy/<clientVersion> WorkBuddy/<clientVersion> CLI/<cliVersion>`。
//
// 5.13.x 起 chat UA 两版统一两段驼峰 WorkBuddy（CN 5.13.2 / GL 5.13.4 真机
// 均为 `WorkBuddy/<ver> WorkBuddy/<ver> CLI/2.185.0`）；只有 RPC 族按 realm 分叉
// （见 rpcUAFor / uaBrandFor）。
func (c *Client) defaultWorkBuddyUAFor(a *auth.Auth) string {
	if c.legacyCN(a) {
		// 5.3.8 的 UA 只有单段 `WorkBuddy/5.3.8`（CLI 包里没有 WorkBuddy/ 串）。
		return "WorkBuddy/" + legacyCNVersion
	}
	ver := c.clientVersionFor(a)
	cli := c.cliVersionFor(a)
	return "WorkBuddy/" + ver + " WorkBuddy/" + ver + " CLI/" + cli
}

// rpcUAFor 桌面端 RPC/REST 层（refresh / report / busy / v3-config / billing）UA：
// 首段即品牌 slug（`<brand>/<ver> <brand>/<ver> CLI/<cli>`）。
// CN 下与 chat 形态同值，只有 global 会分叉。
func (c *Client) rpcUAFor(a *auth.Auth) string {
	if c != nil && c.UserAgent != "" {
		return c.UserAgent
	}
	if c.legacyCN(a) {
		return "WorkBuddy/" + legacyCNVersion
	}
	ver := c.clientVersionFor(a)
	brand := uaBrandFor(a)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + c.cliVersionFor(a)
}

// v3ProbeUA /v3/config 目录探测的 UA：RPC 三段式（真机 CN 5.13.2 / GL 5.13.4 形态）。
func (c *Client) v3ProbeUA(a *auth.Auth) string {
	if c.legacyCN(a) {
		return "WorkBuddy/" + legacyCNVersion
	}
	ver := c.clientVersionFor(a)
	brand := uaBrandFor(a)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + c.cliVersionFor(a)
}

// isCheckinPath 签到族两条路径（只有这两条在客户端里换浏览器 Electron UA）。
func isCheckinPath(p string) bool {
	return strings.HasSuffix(p, "/billing/meter/daily-checkin") ||
		strings.HasSuffix(p, "/billing/meter/checkin-activity-status")
}

// checkinUA 签到族的出站 UA；空串表示沿用 billingUA。
//
// 5.12.0 起客户端只给这两条路径换 UA：resolveCheckinClientUserAgent 取的
// 是 Electron 的 app.userAgentFallback 全串（浏览器形态 + WorkBuddy/<ver> +
// Chrome/Electron），其余 billing 调用仍是 axios 实例。真机抓包：
//
//	CN 5.13.2: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.13.2 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36
//	GL 5.13.4: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddyAI/5.13.4 workbuddy-ai/5.13.4 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36
func (c *Client) checkinUA(a *auth.Auth) string {
	if c == nil || c.attributionClientName() == "SaaS" {
		return ""
	}
	if c.legacyCN(a) {
		// 5.3.8 早于 5.12.0 的签到 UA 切换，签到族仍走 billingUA（axios）。
		return ""
	}
	ver := c.clientVersionFor(a)
	const suffix = " Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	const head = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) "
	if c.globalOn(a) {
		return head + "WorkBuddyAI/" + ver + " workbuddy-ai/" + ver + suffix
	}
	return head + "WorkBuddy/" + ver + suffix
}

// defaultWorkBuddyUA 返回 CN 形态的默认 UA（默认账号形态即 CN，零回归兼容既有调用/测试）。
func (c *Client) defaultWorkBuddyUA() string {
	return c.defaultWorkBuddyUAFor(nil)
}

// userAgent 返回当前出站 UA（chat / FetchModels 路径）。
// 优先级：Client.UserAgent（config user_agent）显式覆盖 > 按账号 realm 的默认 chat UA。
func (c *Client) userAgent(a *auth.Auth) string {
	if c != nil && c.UserAgent != "" {
		return c.UserAgent
	}
	return c.defaultWorkBuddyUAFor(a)
}

// billingUA 白名单类（billing/checkin/banner）出站 UA：**恒为 axios 默认串**。
//
// 真机实测（两版 21/21 条）billing 层走的不是 SDK 客户端而是浏览器 axios 实例，
// UA 就是 `axios/1.16.1`。旧实现发 `WorkBuddy/<ver>` 属「按客户端 UA 推理」的产物，
// 与真机不符。显式 client_name="SaaS" 时不设 UA（保留既有逃生开关）。
func (c *Client) billingUA(a *auth.Auth) string {
	if c == nil || c.attributionClientName() == "SaaS" {
		return ""
	}
	return "axios/1.16.1"
}

// injectDeviceToken 在 req 注入 X-Device-Token 头（仅当取到非空 token）。
func (c *Client) injectDeviceToken(req *http.Request, a *auth.Auth) {
	// 国内 5.3.8 老客户端形状：5.3.8 没有图灵盾 SDK，不发 X-Device-Token。
	if c.legacyCN(a) {
		return
	}
	// 已知企业 / iOA 账号按官方客户端口径不发送 X-Device-Token（登录与刷新链路同）。
	if a != nil && a.IsEnterprise() {
		return
	}
	if tok := c.resolveDeviceToken(a); tok != "" {
		req.Header.Set("X-Device-Token", tok)
	}
}

// CommonHeaders 设置 RPC/REST 层共享的请求头。
//
// 真机形态（official_report_cn_head.txt / official_v3config_head.txt 逐名）：
//   - Accept 宽松值 `application/json, text/plain, */*`
//   - X-Product 恒 SaaS（SKU 段；产品名在 X-IDE-* 与 UA）
//   - UA 走 RPC 形态（首段即品牌 slug）
//   - **不发** Origin / Referer / Accept-Language / X-Requested-With /
//     X-CodeBuddy-Request / X-Machine-ID / X-Session-ID——RPC 层真机一个都没有，
//     这几个头只在 chat 链路出现（见 ChatHeaders）。
func (c *Client) CommonHeaders(req *http.Request, a *auth.Auth) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("User-Agent", c.rpcUAFor(a))
	c.injectClientIdentityHeaders(req, a)
	// 设备风控头：真机 RPC 族（chat/busy、v3/config、report、refresh）恒带
	// X-Device-Token；账号/配置里没有 device_token 时注入函数直接跳过（不伪造）。
	c.injectDeviceToken(req, a)
}

// acceptLanguageFor 按账号 realm 返回 Accept-Language。
//
// **出站已不再调用**：真机桌面端 RPC 层（chat / refresh / v3-config / busy /
// report / billing）全部不发 Accept-Language，只有浏览器 web 层才由 Chromium 自动带。
// 旧实现按 realm 臆测 zh-CN / en-US，实测不成立。保留函数供将来 web 层复用。
func acceptLanguageFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "en-US"
	}
	return "zh-CN"
}

// injectCodeBuddyRequest 在 req 注入 X-CodeBuddy-Request: 1。
// **仅 chat 路径调用**：真机只有 /v2/chat/completions 带该头，其余业务路径一条都没有。
func (c *Client) injectCodeBuddyRequest(req *http.Request) {
	req.Header.Set("X-CodeBuddy-Request", "1")
}

// injectIdentityHeaders 注入官方客户端的身份头族（X-Auth-Method / X-Id-Source / X-Userinfo）。
//
// 三个头都按账号形态**条件发送**，不是常量。客户端 runIdentityHeaders() 等价于：
//
//	有 uid        → X-User-Id = uid（在调用方设置）
//	有 idSource   → X-Id-Source = idSource
//	有 enterprise → X-Enterprise-Id（在调用方设置）
//	有 enterprise 且 tokenSource 非空 → X-Auth-Method = tokenSource
//	有 uid 且（enterprise 或 idSource）→ X-Userinfo = base64(JSON{uin, owner_uin?, id_source?, token_source?})
//
// X-Userinfo 的每一段都是条件拼接：缺哪个字段就不出现该键，而不是写空串。
// 个人号（无企业 ID、无 id_source）三头全不发——与真机一致，补空值反而是伪造指纹。
func (c *Client) injectIdentityHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || a.UID == "" {
		return
	}
	enterprise := strings.TrimSpace(a.EnterpriseID)
	method := a.TokenSource()
	idSource := a.IdSource()
	if idSource != "" {
		req.Header.Set("X-Id-Source", idSource)
	}
	if enterprise == "" && idSource == "" {
		return
	}
	if enterprise != "" && method != "" {
		req.Header.Set("X-Auth-Method", method)
	}
	payload := map[string]any{"uin": a.UID}
	if enterprise != "" {
		payload["owner_uin"] = enterprise
	}
	if idSource != "" {
		payload["id_source"] = idSource
	}
	if enterprise != "" && method != "" {
		payload["token_source"] = method
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req.Header.Set("X-Userinfo", base64.StdEncoding.EncodeToString(raw))
}

// privateDataHeaderValue 出站 X-Private-Data 取值。
//
// 客户端逻辑：开了模型优化 → 声明 false（允许用于改进）；企业版或用户关掉优化 → true。
// 真机：国内个人号 `false`；国际版发行版默认关优化 → `true`；企业版 `true`。
func privateDataHeaderValue(a *auth.Auth) string {
	if a == nil {
		return "false"
	}
	if a.IsEnterprise() || a.IsGlobal() {
		return "true"
	}
	return "false"
}

// ChatMeta 一次 chat 出站的会话头族元数据（issue #35：后台按 X-Conversation-Request-ID
// 聚合请求，官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID）。
// handler 在轮转循环外生成 conversationID / conversationRequestID，循环内每次出站
// 复用同值；TraceID 透传入站值（空 = 按会话源派生）。
// messageID（消息级，每条独立）由 ChatHeaders 内部生成，无需外部可见。
type ChatMeta struct {
	ConversationID        string // X-Conversation-ID：透传入站值，空则按会话源派生
	ConversationRequestID string // X-Conversation-Request-ID / X-Root-Request-ID：聚合主键，必发
	// ConvSource 粘性会话键（调用方的 bindKey）：链路 trace / 父 span / acp 的派生源。
	// 同会话恒定、跨会话与跨账号互不相同；空则退回 ConversationID，再空则随机。
	ConvSource string
	TraceID    string // X-Trace-ID：入站透传值优先；空则按 (uid, 会话源) 派生
	// AgentType X-Agent-Type 场景枚举：空 = main（用户主对话）。网关自发/辅助调用填 auxiliary。
	AgentType string
	// HeaderBudget 本次尝试「等到响应头」的预算上限（0 = 不额外约束，仍受
	// ResponseHeaderTimeout 约束）。网关按客户端剩余 deadline 收敛后传入，
	// 避免客户端只剩几秒时还按 120s 硬等——那样用户只会拿到无信息量的 499。
	// 只约束**响应头之前**：Do 返回后立刻停表，正文/长生成不受影响。
	HeaderBudget time.Duration
	// PromptCacheKey 客户端显式携带的 prompt_cache_key 按账号隔离后的值；
	// 空表示不改写客户端原字段（缺省注入仍按 (uid, 会话) 生成）。
	PromptCacheKey string
}

// ForAccount 返回按账号隔离后的会话头族元数据副本（换号不沿用旧账号的会话 ID）：
//   - ConversationID / ConversationRequestID / TraceID 都按 (uid, 原值) 重新派生：
//     同账号内多轮、重试、降级保持稳定值，换到别的账号则是该号自己的独立 ID；
//   - ConvSource / AgentType / HeaderBudget 原样保留。
//
// 客户端给了 conversation_id 的请求不能原样发给所有账号：同一会话 id 短时间内出现在
// 两个 X-User-Id 下就是号池轮换特征。uid 或原值为空时原样返回（不伪造）。
func (m ChatMeta) ForAccount(uid string) ChatMeta {
	m.ConversationID = scopedConversationID(uid, m.ConversationID)
	m.ConversationRequestID = scopedTurnID(uid, m.ConversationRequestID)
	m.TraceID = scopedTraceID(uid, m.TraceID)
	m.PromptCacheKey = scopedPromptCacheKey(uid, m.PromptCacheKey)
	return m
}

// ChatHeaders 在 common 之上加 chat 专属头族。
// 缺省字段用 X-No-* 约定（仅 Authorization / User-Id 两条，与真机一致）。
// clientIP 为本次请求的客户端 IP（按参数传递，不读共享字段——避免并发串扰）；
// PassthroughIP=false 或 clientIP 为空时不注入 IP 头。
func (c *Client) ChatHeaders(req *http.Request, a *auth.Auth, clientIP string, meta ChatMeta) {
	c.CommonHeaders(req, a)
	// chat 与 RPC 层的差异（真机逐头）：Accept 只发 application/json（照样收 SSE）；
	// 带 X-Requested-With；UA 首段恒驼峰（见 defaultWorkBuddyUAFor）。
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("User-Agent", c.userAgent(a))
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
	// 企业/域头：**只发有值的**。真机个人号两个方向都不发 X-No-Enterprise-Id /
	// X-No-Department-Info（那是 CodeBuddy CLI 的约定，不是 WorkBuddy 桌面端形态）。
	if a != nil && !a.IsGlobal() {
		if a.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		}
		// X-Domain 必发裸主机名：真机 chat 恒带 `X-Domain: www.workbuddy.cn`，
		// auth 文件没写 domain 时按 chat base 的主机回落——缺该头同样是可判别形态。
		req.Header.Set("X-Domain", c.chatHost(a))
	} else {
		c.injectGlobalChatHeaders(req, a)
	}
	// 用量归属头：X-Product 恒 SaaS，X-IDE-* 承载产品名与版本。
	c.injectAttribution(req, a)
	// X-Private-Data：企业版 / 国际版发行版默认关模型优化 → true；国内个人号 → false。
	req.Header.Set("X-Private-Data", privateDataHeaderValue(a))
	// 身份头族（X-Auth-Method / X-Id-Source / X-Userinfo）：个人号三头全不发。
	c.injectIdentityHeaders(req, a)
	// 客户端 IP 透传（仅 PassthroughIP=true 且本次请求带 IP）。
	c.injectClientIP(req, clientIP)
	// 设备风控头：auth 每号 > config 全局 > 文件兜底；空则不注入。
	c.injectDeviceToken(req, a)
	// 会话头族（对话/请求/消息/B3/ACP/baggage），见 injectConversationHeaders。
	uid := ""
	if a != nil {
		uid = a.UID
	}
	c.injectConversationHeaders(req, uid, meta)
	// SDK / agent 段指纹头（x-stainless-* / x-agent-type / x-agent-intent）。
	c.injectClientSDKHeaders(req, a, meta.AgentType)
	// X-CodeBuddy-Request：真机仅 chat 携带。
	c.injectCodeBuddyRequest(req)
	// X-Agent-Runtime：桌面端本地对话恒为 local-agent（5.3.8 没有该头）。
	if !c.legacyCN(a) {
		req.Header.Set("X-Agent-Runtime", agentRuntimeLocal)
	}
	// baggage：W3C 传播头，与同请求的会话 ID 保持一致。
	c.injectBaggage(req, meta)
}

// injectGlobalChatHeaders global 账号的 chat 域声明头。
//
// 只发 X-Domain：真机国际版个人号不发 X-No-Enterprise-Id（旧实现按 CLI 约定补的
// 哨兵头）。域取 chat base 主机名，保证与请求实际落点一致。
func (c *Client) injectGlobalChatHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || !a.IsGlobal() {
		return
	}
	req.Header.Set("X-Domain", c.chatHost(a))
}

// injectConversationHeaders 注入官方客户端会话头族（issue #35 后台聚合）。
// 头族分四层，各司其职：
//   - X-Conversation-ID：优先透传调用方的会话 ID；缺失时按会话源派生稳定的
//     UUIDv7（真机恒为 `01a1815d-…` 时间有序形态；32 位无横线串是相反的形态）。
//     国际版渠道校验要求三个 X-Conversation-* 头齐全，缺任一个会报
//     400 code=11-128 "conversation id missing"（issue #187 / #188）。
//   - X-Conversation-Request-ID：**对话轮级聚合主键**，必发。一次 user send 内的
//     所有 tool call/重试/换号/降级复用同一个 → 后台按它聚合成一条（不再碎片化）。
//   - X-Conversation-Message-ID = X-Request-ID：消息级，每条独立（32 位 hex）。
//   - X-Root-Request-ID：= conversationRequestID（根请求追踪）。
//   - X-Trace-ID：入站透传优先；否则按 (uid, 会话源) 派生 32 hex，**同会话恒定**。
//   - X-B3-* / b3 / traceparent：链路族，trace 跟随 X-Trace-ID，父 span 同会话恒定、
//     span 每次调用新值。
//   - acp-connection-id：客户端标准出站头族成员，同 (账号, 会话) 稳定的 UUIDv7。
func (c *Client) injectConversationHeaders(req *http.Request, uid string, meta ChatMeta) {
	convReqID := meta.ConversationRequestID
	if convReqID == "" {
		// 零值 meta（直接调 ChatHeaders 的调用方/测试）也要保证聚合主键必发：
		// 本级补一个 32 hex，调用方（handler）已生成稳定的不走到这里。
		convReqID = session.NewMessageID()
	}
	// convSrc 网关的粘性会话键：会话级稳定值的唯一来源。
	convSrc := conversationSource(meta)
	messageID := session.NewMessageID()
	switch {
	case meta.ConversationID != "":
		req.Header.Set("X-Conversation-ID", meta.ConversationID)
	case convSrc != "":
		// 客户端没声明会话：用与 prompt_cache_key 同源的 uid 隔离键派生，
		// 同会话稳定、跨账号互不相同。
		req.Header.Set("X-Conversation-ID", buildTimeOrderedUUID(uid, convSrc, ""))
	default:
		req.Header.Set("X-Conversation-ID", session.NewTimeOrderedID())
	}
	req.Header.Set("X-Conversation-Request-ID", convReqID)
	req.Header.Set("X-Conversation-Message-ID", messageID)
	req.Header.Set("X-Request-ID", messageID)
	req.Header.Set("X-Root-Request-ID", convReqID)
	// X-Trace-ID 与 request id **互不回落**：真机 X-Trace-ID 恒为一条独立 32 hex，
	// 与 X-Conversation-Request-ID（时间有序 ID）从无相等；空则回落它会让两族头
	// 恒等，是「网关自造」的可见痕迹。
	traceID := effectiveTraceID(uid, meta)
	req.Header.Set("X-Trace-ID", traceID)
	b3Trace := traceID
	if !validTraceID(b3Trace) {
		b3Trace = messageID // 入站透传值非法（含横线/超长/非 hex）→ 回落恒 32 hex
	}
	req.Header.Set("X-B3-TraceId", b3Trace)
	// SpanId 每次调用独立随机：真机同会话内逐次变化，且与 trace/request 无关系。
	spanID := session.NewSpanID()
	req.Header.Set("X-B3-SpanId", spanID)
	// ParentSpanId 同会话恒定：真机挂在会话上下文上（auxiliary 与 main 混发也共用）。
	parentSpanID := ""
	if convSrc != "" {
		parentSpanID = sessionParentSpanID(uid, convSrc)
	} else {
		// 无会话源（零值 meta / 面板任务）：没有「会话」可挂，退回独立随机值。
		parentSpanID = session.NewSpanID()
	}
	req.Header.Set("X-B3-ParentSpanId", parentSpanID)
	req.Header.Set("X-B3-Sampled", "1")
	// B3 单头与 W3C traceparent：真机两版都双发（只有三件套才是残缺形态）。
	req.Header.Set("b3", b3Trace+"-"+spanID+"-1-"+parentSpanID)
	req.Header.Set("traceparent", "00-"+b3Trace+"-"+spanID+"-01")
	// acp-connection-id：同 (账号, 会话) 稳定的客户端同形态 UUIDv7。
	if convSrc != "" {
		req.Header.Set("acp-connection-id", buildTimeOrderedUUID(uid, convSrc, "acp"))
	} else {
		req.Header.Set("acp-connection-id", session.NewTimeOrderedID())
	}
}

// injectClientSDKHeaders 注入 x-stainless-* 与 x-agent-* 两族出站头。
// 仅在 chat 路径调用（billing / checkin 等 REST 域没有真机对照证据，不臆造）。
func (c *Client) injectClientSDKHeaders(req *http.Request, a *auth.Auth, agentType string) {
	if agentType == "" {
		agentType = agentTypeMain
	}
	legacy := c.legacyCN(a)
	sdkVer := clientSDKVer
	if legacy {
		// 5.3.8 内置 openai-node 6.25.0；也没有 X-Agent-Type / X-Agent-Core /
		// X-Feature-Module（这三头 5.13.x CLI 才有）。
		sdkVer = legacyCNSDKVer
	} else {
		req.Header.Set("X-Agent-Type", agentType)
	}
	req.Header.Set("X-Agent-Intent", agentIntentCraft)
	req.Header.Set("x-stainless-lang", clientLang)
	req.Header.Set("x-stainless-package-version", sdkVer)
	req.Header.Set("x-stainless-os", clientOS)
	req.Header.Set("x-stainless-arch", clientArch)
	req.Header.Set("x-stainless-runtime", clientRuntime)
	req.Header.Set("x-stainless-runtime-version", clientNodeVer)
	req.Header.Set("x-stainless-retry-count", "0")
	if legacy {
		return
	}
	// 5.13.x CLI 的 ModelProvider 给每条模型请求无条件写的两个头。
	req.Header.Set("X-Agent-Core", agentCoreValue)
	fm := featureModuleValue
	if agentType == agentTypeMain {
		fm = featureModuleLocalTask
	}
	req.Header.Set("X-Feature-Module", fm)
}

// injectBaggage 注入 W3C `baggage` 头，对齐客户端 chat 出站形态。
//
// 5.13.x 真机（main 与 auxiliary 两条链同形，只有 client_send_time 不同）是 8 个成员，
// 顺序固定：
//
//	baggage: buddyId=,buddyName=,workbuddy.prompt_request_id=<traceId>,
//	         workbuddy.client_send_time=<ms>,codebuddy.session_id=<conv>,
//	         workbuddy.client_platform=pc,codebuddy.conversation_request_id=<req>,
//	         x-agent-intent=craft
func (c *Client) injectBaggage(req *http.Request, meta ChatMeta) {
	conv := meta.ConversationID
	if conv == "" {
		conv = req.Header.Get("X-Conversation-ID")
	}
	reqID := meta.ConversationRequestID
	if reqID == "" {
		reqID = req.Header.Get("X-Conversation-Request-ID")
	}
	trace := req.Header.Get("X-Trace-ID")
	if trace == "" {
		trace = req.Header.Get("X-B3-TraceId")
	}
	req.Header.Set("baggage", "buddyId=,buddyName="+
		",workbuddy.prompt_request_id="+trace+
		",workbuddy.client_send_time="+strconv.FormatInt(time.Now().UnixMilli(), 10)+
		",codebuddy.session_id="+conv+
		",workbuddy.client_platform=pc"+
		",codebuddy.conversation_request_id="+reqID+
		",x-agent-intent="+agentIntentCraft)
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
// X-Product **恒为 SaaS**（SKU 段），产品名只放在 X-IDE-*：真机两版实测如此。
// 让 X-Product 也取客户端名是「同名不同值」，比多一个头更容易被规则命中。
// 显式 ClientName="SaaS" 时只声明 SKU、不补 X-IDE-*（旧行为，保留兼容）。
func (c *Client) injectAttribution(req *http.Request, a *auth.Auth) {
	name := c.attributionClientName()
	req.Header.Set("X-Product", "SaaS")
	if name == "SaaS" {
		return
	}
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-IDE-Name", name)
	req.Header.Set("X-IDE-Type", name)
	req.Header.Set("X-IDE-Version", c.clientVersionFor(a))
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

// chatHost 当前 chat base 的裸主机名（X-Domain 用），空 base 回落 www.workbuddy.cn。
// 客户端 X-Domain 恒为主机名，不带 scheme 与端口。
func (c *Client) chatHost(a *auth.Auth) string {
	return hostOf(c.chatBase(a), "www.workbuddy.cn")
}

// billingHost 当前 billing base 的裸主机名（X-Domain 兜底用）。
func (c *Client) billingHost(a *auth.Auth) string {
	return hostOf(c.billingBase(a), "www.workbuddy.cn")
}

// hostOf 从 base URL 剥出裸主机名（去 scheme、路径与端口）。空 base 回落 fallback。
func hostOf(base, fallback string) string {
	if i := strings.Index(base, "://"); i >= 0 {
		base = base[i+3:]
	}
	if i := strings.IndexByte(base, '/'); i >= 0 {
		base = base[:i]
	}
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	if base == "" {
		return fallback
	}
	return base
}

// BillingHeaders billing 接口请求头。
//
// 真机形态（billing / checkin / resource-summary 21/21 条）：UA 恒 axios、必带
// X-Request-ID 与 X-Domain、**不带** X-CodeBuddy-Request / Accept-Language。
func (c *Client) BillingHeaders(req *http.Request, a *auth.Auth) {
	// AccessToken 加锁快照（同 ChatHeaders：keepalive 可在 a.mu 内改写）。
	req.Header.Set("Authorization", "Bearer "+a.AccessTokenValue())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	// 真机 billing 族 21/21 条都是四段声明（与 chat / report 同值）；显式声明关闭
	// net/http 透明解压，响应由 doJSON 的 decodeResponseBody 解。
	req.Header.Set("Accept-Encoding", "gzip, compress, deflate, br")
	// X-Request-ID：真机 billing 族必带，值纯随机 32 hex。
	req.Header.Set("X-Request-ID", session.NewMessageID())
	if c != nil && c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	} else if ua := c.checkinUA(a); ua != "" && isCheckinPath(req.URL.Path) {
		req.Header.Set("User-Agent", ua)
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
	// X-Domain：真机恒发裸主机名，且**与请求实际落点同域**（CN 实测：billing 请求打
	// www.workbuddy.cn，该头也是 www.workbuddy.cn）。不能回落到 auth 里的签发域——
	// 老账号文件常写着 www.codebuddy.cn，与落点不一致，属「头与请求打架」的形态。
	req.Header.Set("X-Domain", c.billingHost(a))
	// 设备风控头：billing 域（report/travel/balance/checkin）同样注入。
	c.injectDeviceToken(req, a)
	// X-Client-* 身份头：billing 域真机同样带，与 RPC 层同口径按 realm 隔离。
	c.injectClientIdentityHeaders(req, a)
}

// RefreshHeaders refresh 端点专属头（X-Refresh-Token 只允许出现在这里）。
//
// 真机逐头：Accept 宽松值、X-Domain / X-Product、X-Refresh-Token 与
// X-Auth-Refresh-Source: plugin、**旧 access token 与 refresh token 同时发**、
// X-Request-ID / X-User-Id 齐全；不带 X-CodeBuddy-Request / Accept-Language。
func (c *Client) RefreshHeaders(req *http.Request, a *auth.Auth) {
	c.CommonHeaders(req, a)
	req.Header.Set("X-Refresh-Token", a.RefreshToken)
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
	}
	// X-Auth-Refresh-Source 对齐官方客户端 refresh 渠道标识 "plugin"（D3）。
	req.Header.Set("X-Auth-Refresh-Source", "plugin")
	req.Header.Set("X-Product", "SaaS")
	// Authorization：真机 refresh 同时带旧 access token（与 chat 相反，chat 绝不带 RT）。
	if at := a.AccessTokenValue(); at != "" {
		req.Header.Set("Authorization", "Bearer "+at)
	} else {
		req.Header.Set("X-No-Authorization", "true")
	}
	req.Header.Set("X-Request-ID", session.NewMessageID())
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	}
	if d := a.DomainValue(); d != "" {
		req.Header.Set("X-Domain", d)
	} else {
		req.Header.Set("X-Domain", c.chatHost(a))
	}
}
