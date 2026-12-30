// Package loginsite 官方登录站点表与登录协议常量（对齐 WorkBuddy 桌面端 /
// CodeBuddy CLI 的域表与 auth 模块码表）。
//
// 为什么单独一个包：设备授权链路有两个调用方——面板内嵌流程（internal/panel/login.go）
// 与命令行工具（cmd/login）。域表、UA 版本、登录码语义一旦在两处各写一份，就会出现
// 「面板能登、CLI 工具不能登」这种最难查的分叉。所有官方口径收敛在这里，两处只做
// 流程编排。
//
// 登录站点只保留两个：国内版（www.workbuddy.cn）与国际版（www.workbuddy.ai）。
// 授权链接由 auth/state 的响应决定，而响应形态取决于请求的 `platform` 与 `X-Domain`：
//
//	platform=CLI         → copilot.tencent.com/login（旧 CLI 口径，不是桌面端登录页）
//	platform=workbuddy   → www.workbuddy.cn/login（国内桌面端）
//	platform=workbuddy-ai→ www.workbuddy.ai/login（国际桌面端）
//
// 2026-12-06 实测三组（空 body，仅取 authUrl）：
//
//	CN copilot.tencent.com ?platform=workbuddy    → https://www.workbuddy.cn/login?...
//	CN copilot.tencent.com ?platform=CLI          → https://copilot.tencent.com/login?...
//	GL www.workbuddy.ai    ?platform=workbuddy-ai → https://www.workbuddy.ai/login?...
package loginsite

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ClientVersion 官方 CodeBuddy CLI 版本（仅作未复核站点的 UA/version 兜底）。
// 两个分发包内置 CLI 2.181.0/2.185.0；此处保留 CLI 兜底版本 2.181.0。只作用于登录链路；
// chat 侧 UA 另按账号身份分档（见 upstream/headers.go），两者不同源、不要合并。
const ClientVersion = "2.181.0"

// ClientUA 设备授权链路的兜底 User-Agent（CodeBuddy CLI 家族形态）。
// 两个登录站点都已按真机口径配 Site.UserAgent，这里只供未复核站点兜底。
const ClientUA = "CLI/" + ClientVersion + " CodeBuddy/" + ClientVersion

// WorkBuddy 桌面端版本与内置 CLI 版本（真机 UA 段）。
//
// 2026-10-30 拆包：cli/product.json genieVersion / package.json version
// + resources/install-manifest.json appVersion 三处一致；内置 CLI 段随包走。
// 国内 5.13.1（内置 CLI 2.185.0）与国际 5.12.5（内置 CLI 2.181.0）。
const (
	ClientVersionWorkBuddyCN  = "5.13.2"
	ClientVersionWorkBuddyGL  = "5.13.4"
	ClientVersionBuiltinCLICN = "2.185.0"
	ClientVersionBuiltinCLIGL = "2.185.0"
	// LegacyCNVersion 国内 5.3.8 老客户端版本（beta 对照开关用）。
	LegacyCNVersion = "5.3.8"
)

// ApplyLegacyCN 把国内登录站点切成 5.3.8 老客户端形态（beta 对照开关）：
// 授权链接 version 与设备码端点 UA 都改成单段 WorkBuddy/5.3.8（5.3.8 没有内置 CLI 段）。
// 只改国内 workbuddy 站点，不动 codebuddy-cn 与 intl。
func ApplyLegacyCN() {
	siteCN.Version = LegacyCNVersion
	siteCN.UserAgent = "WorkBuddy/" + LegacyCNVersion
}

// 站点标识（对外 API 取值）。
const (
	SiteCN   = "cn"   // 国内版：API copilot.tencent.com，登录页 www.workbuddy.cn
	SiteIntl = "intl" // 国际版：API/登录页 www.workbuddy.ai
	// SiteWorkBuddy 旧桌面端国际站的兼容别名：与 SiteIntl 是同一个站点，
	// 老前端/老脚本传 site=workbuddy 时零回归，不再单独暴露第三个选项。
	SiteWorkBuddy = "workbuddy"
	// SiteCodeBuddyCN 国内 CodeBuddy 站（codebuddy.cn）：与 cn 同属国内账号体系，
	// 但设备码端点与登录页都在 www.codebuddy.cn，签出的 token iss/domain 为
	// codebuddy.cn。实测其 auth/token 也可用 copilot.tencent.com 查询，这里仍用
	// 站点自身域，避免与 workbuddy 会话治理混在一起。
	SiteCodeBuddyCN = "codebuddy-cn"
)

// Realm 取值（池内分域标识，与 auth.Realm() 输出一致）。
const (
	RealmCN     = "cn"
	RealmGlobal = "global"
)

// Site 一个登录站点的全部端点要素。
type Site struct {
	ID     string
	Realm  string // 落盘 realm：cn / global
	API    string // 上游 API base（三端点同域）
	Origin string // Origin/Referer（仅授权页跳转用；设备码三端点不发）
	// Platform 设备授权 `?platform=` 的取值，来自各分发包 product.json 的
	// authentication.attributes.platform。它同时决定 authUrl 的登录页主机：
	// workbuddy → www.workbuddy.cn，workbuddy-ai → www.workbuddy.ai。
	Platform string
	// UserAgent 设备码三端点的 UA（桌面端 RPC 族，与业务链路同源）。
	UserAgent string
	// Domain 设备码端点的 X-Domain 取值（前端主机名，不是 API base）。
	Domain string
	// Version 授权链接的 version 参数（官方客户端写自己的包版本）。
	Version string
}

var (
	siteCN = Site{
		ID: SiteCN, Realm: RealmCN,
		API: "https://www.workbuddy.cn", Origin: "https://www.workbuddy.cn",
		Platform:  "workbuddy",
		UserAgent: "WorkBuddy/" + ClientVersionWorkBuddyCN + " WorkBuddy/" + ClientVersionWorkBuddyCN + " CLI/" + ClientVersionBuiltinCLICN,
		Domain:    "www.workbuddy.cn",
		Version:   ClientVersionWorkBuddyCN,
	}
	// 国内 CodeBuddy：platform 只认 CLI（真机 CodeBuddy/2.63.2 形态），
	// 登录页 https://www.codebuddy.cn/login?platform=CLI&state=…
	siteCodeBuddyCN = Site{
		ID: SiteCodeBuddyCN, Realm: RealmCN,
		API: "https://www.codebuddy.cn", Origin: "https://www.codebuddy.cn",
		Platform:  "CLI",
		UserAgent: "CLI/2.63.2 CodeBuddy/2.63.2",
		Domain:    "www.codebuddy.cn",
		Version:   "2.63.2",
	}
	siteIntl = Site{
		ID: SiteIntl, Realm: RealmGlobal,
		API: "https://www.workbuddy.ai", Origin: "https://www.workbuddy.ai",
		Platform:  "workbuddy-ai",
		UserAgent: "workbuddy-ai/" + ClientVersionWorkBuddyGL + " workbuddy-ai/" + ClientVersionWorkBuddyGL + " CLI/" + ClientVersionBuiltinCLIGL,
		Domain:    "www.workbuddy.ai",
		Version:   ClientVersionWorkBuddyGL,
	}
)

// For 按站点标识返回站点定义；空/未知 → 国内站（零回归）。
// workbuddy 是 intl 的旧别名，映射到同一个站点。
func For(id string) Site {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case SiteIntl, SiteWorkBuddy:
		return siteIntl
	case SiteCodeBuddyCN:
		return siteCodeBuddyCN
	}
	return siteCN
}

// Default 缺省站点（国内站）。
func Default() Site { return siteCN }

// ForRealm 按 realm 映射站点：global → 国际版 workbuddy.ai（历史行为，保证
// 只传 realm 的老调用方语义不变），cn → 国内站。
func ForRealm(realm string) Site {
	if strings.TrimSpace(realm) == RealmGlobal {
		return siteIntl
	}
	return siteCN
}

// ValidID 报告 id 是否是已知站点标识（含旧别名 workbuddy）。
func ValidID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case SiteCN, SiteIntl, SiteWorkBuddy, SiteCodeBuddyCN:
		return true
	}
	return false
}

// Endpoints 返回设备授权三端点（auth/state、token、account）与 Origin。
//
// platform 取站点自己的 Platform（真机 CN=workbuddy / GL=workbuddy-ai），
// 不再硬编码 CLI——那会拿到 copilot.tencent.com 的旧登录页。
func (s Site) Endpoints() (state, token, account, origin string) {
	platform := s.Platform
	if platform == "" {
		platform = "workbuddy"
	}
	return s.API + "/v2/plugin/auth/state?platform=" + platform,
		s.API + "/v2/plugin/auth/token?state=",
		s.API + "/v2/plugin/login/account?state=",
		s.Origin
}

// 官方国际域主机（按 auth 文件 domain 选用，不按 realm 猜）。
const (
	BaseOfficial  = "https://www.codebuddy.ai" // 官方 CLI 国际站（老账号签发域）
	BaseWorkBuddy = "https://www.workbuddy.ai" // 国际桌面端
)

// BaseForDomain 按 auth 文件的 domain 返回国际域上游 base：
//
//	*.codebuddy.ai → BaseOfficial
//	*.workbuddy.ai → BaseWorkBuddy
//	其它/空        → ""（调用方回落配置或默认值，不猜域）
//
// 国际域两套主机名并存（老账号 codebuddy.ai、桌面端 workbuddy.ai），用 realm
// 决定 base 必然把一半账号打到非其签发域。
func BaseForDomain(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	switch {
	case d == "codebuddy.ai" || strings.HasSuffix(d, ".codebuddy.ai"):
		return BaseOfficial
	case d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai"):
		return BaseWorkBuddy
	}
	return ""
}

// EndpointHeaders 设备码三端点的公共出站头族（真机形态）。
//
//	accept: application/json, text/plain, */*
//	user-agent: <Site.UserAgent>（RPC 族；空则回落 ClientUA）
//	x-product: SaaS
//	x-request-id: 32 hex 纯随机（无时间前缀）
//
// 不含 Content-Type（只有 POST 带）、不含 Origin / Referer / X-Requested-With
// —— 真机三端点都不发浏览器痕迹。端点差异见 HeadersForState / Token / Account。
func (s Site) EndpointHeaders() map[string]string {
	return map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"User-Agent":       s.userAgent(),
		"X-Product":        "SaaS",
		"X-Request-ID":     newTraceID(),
		"X-Requested-With": "XMLHttpRequest",
	}
}

// loginDeviceName 国内版 5.13.1 起 auth/state 附加的 X-Device-Name（官方按 macOS 设备画像发送，
// 取不到真实主机名时用固定画像；值做 PathEscape）。国际版不发。
const loginDeviceName = "MacBook Pro"

// newTraceID 生成 32 hex 纯随机请求 ID（真机 X-Request-ID 形态）。
func newTraceID() string {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		ms := time.Now().UnixMilli()
		return fmt.Sprintf("%012x%020x", ms, uint64(ms))
	}
	return hex.EncodeToString(b[:])
}

// userAgent 站点 UA：真机口径优先，未复核站点回落 ClientUA。
func (s Site) userAgent() string {
	if s.UserAgent != "" {
		return s.UserAgent
	}
	return ClientUA
}

// host 设备码端点的 X-Domain 取值：站点显式 Domain 优先，否则回落 Origin 主机名。
func (s Site) host() string {
	if s.Domain != "" {
		return s.Domain
	}
	h := strings.TrimPrefix(strings.TrimPrefix(s.Origin, "https://"), "http://")
	return strings.TrimSuffix(h, "/")
}

// sentinelNo 未鉴权/未落库端点的 x-no-* 哨兵头（真机值是字符串 "true"）。
func sentinelNo(noAuth bool) map[string]string {
	out := map[string]string{
		"X-No-User-Id":         "true",
		"X-No-Enterprise-Id":   "true",
		"X-No-Department-Info": "true",
	}
	if noAuth {
		out["X-No-Authorization"] = "true"
	}
	return out
}

// HeadersForState POST /v2/plugin/auth/state 的出站头。
func (s Site) HeadersForState(deviceToken string) map[string]string {
	h := s.EndpointHeaders()
	h["Content-Type"] = "application/json"
	h["X-Domain"] = s.host()
	h["X-Custom-Channel-Id"] = "unknown"
	for k, v := range sentinelNo(true) {
		h[k] = v
	}
	if deviceToken != "" {
		h["X-Device-Token"] = deviceToken
	}
	// 国内版桌面端 5.13.1 起 auth/state 另带设备画像头（同一登录内两条 Device-Id 一致）：
	// 上游把 X-Device-Id 写进签发令牌的 device_id claim（实测）。
	if s.Platform == "workbuddy" {
		devID := NewLoginSessionID()
		h["X-Device-Id"] = devID
		h["X-Channel-Device-Id"] = devID
		h["X-Device-Name"] = url.PathEscape(loginDeviceName)
	}
	return h
}

// HeadersForToken GET /v2/plugin/auth/token 的出站头（真机没有 x-domain）。
func (s Site) HeadersForToken() map[string]string {
	h := s.EndpointHeaders()
	for k, v := range sentinelNo(true) {
		h[k] = v
	}
	return h
}

// HeadersForAccount GET /v2/plugin/login/account 的出站头。
func (s Site) HeadersForAccount(accessToken string) map[string]string {
	h := s.EndpointHeaders()
	h["X-Domain"] = s.host()
	for k, v := range sentinelNo(false) {
		h[k] = v
	}
	if accessToken != "" {
		h["Authorization"] = "Bearer " + accessToken
	}
	return h
}

// 官方登录业务码（CLI auth 模块枚举）。语义分两类，混为一谈会让用户在本该立刻
// 报错的场景白等满 TTL：
//
//	11217 RetryFetchToken   / 12151 RetryFetchAccount  → 还没登完，继续轮询
//	12005 LicenseSeatLimit  / 11212 LicenseExpired / 11216 TrialExpired → 终态
const (
	CodeRetryFetchToken   = 11217
	CodeRetryFetchAccount = 12151
	CodeLicenseSeatLimit  = 12005
	CodeLicenseExpired    = 11212
	CodeTrialExpired      = 11216
)

// CodePending 报告该业务码是否表示「登录进行中，应继续轮询」。
func CodePending(code int) bool {
	return code == CodeRetryFetchToken || code == CodeRetryFetchAccount
}

// CodeFatal 报告该业务码是否属于官方定义的终态许可错误（SignLicenseError）。
func CodeFatal(code int) bool {
	switch code {
	case CodeLicenseSeatLimit, CodeLicenseExpired, CodeTrialExpired:
		return true
	}
	return false
}

// DecorateAuthURL 按真机实测补齐授权链接参数：
//
//	version=<site.Version>      官方写自己的包版本（CN 5.13.1 / GL 5.12.5，与 UA 同源）；
//	                            CN 授权页会把它转给 console/auth/risk-context
//	loginSessionId=<id>         官方客户端本地生成的登录会话标识；只对 platform=workbuddy
//	                            （CN）追加，授权页读它并原样带进 signin-callback
//	ww_device_nonce=<nonce>     官方仅 platform=workbuddy 且拿到设备 nonce 时加
//
// 2026-11-14 两侧真机链接原文（脱敏）：
//
//	CN : /login?platform=workbuddy&state=…&version=5.13.1&loginSessionId=<uuid>
//	          &traceparent=00-…&login_owner_id=<uuid>&ww_device_nonce=<nonce>
//	GL : /login/?platform=workbuddy-ai&state=…&version=<GL 包版本>
//
// traceparent / login_owner_id 是客户端自己的链路与宿主标识，本仓没有等价物，
// 不伪造。raw 解析失败时原样返回。
func DecorateAuthURL(raw string, s Site, nonce, sessionID string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	version := s.Version
	if version == "" {
		version = ClientVersion
	}
	if q.Get("version") == "" {
		q.Set("version", version)
	}
	if s.Platform == "workbuddy" && sessionID != "" && q.Get("loginSessionId") == "" {
		q.Set("loginSessionId", sessionID)
	}
	if s.Platform == "workbuddy" && nonce != "" && q.Get("ww_device_nonce") == "" {
		q.Set("ww_device_nonce", nonce)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// NewLoginSessionID 生成 uuid v4 形态的登录会话标识。
//
// 官方由客户端本地生成、只做透传（授权页读它再编进回调），不是服务端签发的
// 凭证，所以本地随机即可；用 v4 形状只是为了与真机同一形态。
func NewLoginSessionID() string {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
