// hint.go 网关错误附加说明字段（error.gateway_hint）的单一事实来源。
//
// 纪律（任务书 gateway-hint）：
//   - error.message 永远是上游 body 原文透传（5755fe3 透传原则不动）；
//     gateway_hint 只做与 message **并列**的网关视角补充说明，绝不替换/包装 message。
//   - 文案集中在本文件（一张 Kind 表 + 11133/11135 形态判定），按 ErrKind + 上下文
//     （请求带图/模型目录能力）映射，不散落 handler 的 if-else。
//   - 未覆盖形态返回空串 → 响应不带该字段（不编造）。
//   - hint 措辞是英文（错误响应面向客户端工具链，英文是通用口径）。
package upstream

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// GatewayHint 按错误形态返回网关视角的补充说明（error.gateway_hint 字段值）。
// msg 是上游错误 body 原文（或 SSE error 帧 payload）；kind 是权威分类
// （Classify / *Error 信封）。返回空串 = 未覆盖形态，调用方不带字段。
//
// ctx 携带判定 hint 所需的请求侧上下文（零值合法，信息缺失时相关形态退为中性
// hint 或无 hint）：
//   - HasImage：请求体是否携带 image_url part（11133 的「模型不支持图片」指向前提）；
//   - Model / ModelInCatalog / ModelSupportsImages：模型目录对该模型的
//     supports_images 声明（目录未收录 → 不做「不支持」判定，防查不到误判成不支持）。
//
// 判定次序：11133/11135 上游业务码**先于** Kind 表——实测这两族归 ErrClient/
// ErrBadParams 皆有可能（Classify 词表不含 11133），hint 层自带判定（hint 是补充
// 说明非权威分类，误判代价只是多一条中性补充说明）；其余走 Kind 一对一映射。
func GatewayHint(kind ErrKind, msg string, ctx HintContext) string {
	// 11103「Backend [x] is not supported」：该模型的上游后端没启用/配置不全，换号无用。
	// 必须排在 isModelParamInvalid 的通用文案之前，否则客户端只看到「参数被拒」，
	// 会去改参数而不是换模型。
	if hasBusinessCode(msg, "11103") || codeMarker(strings.ToLower(msg), "11103") {
		return "this model's backend is not enabled upstream (11103); switching accounts will not help — switch model"
	}
	// 11133 model_param_invalid 家族（图片回归实测：不支持图片的模型传图，或任意
	// 参数被模型供应商拒绝）。只有请求确实带图、且目录能对该模型做出「不支持图片」
	// 的判定时才给「换模型」指向，否则退中性参数形态（可能是任意参数问题，不点名图片）。
	if isModelParamInvalid(msg) {
		if ctx.HasImage && ctx.ModelInCatalog && !ctx.ModelSupportsImages {
			return "model " + ctx.Model + " does not support images; pick one with supports_images=true from /v1/models"
		}
		return "request parameters were rejected by the model provider; check message format and model capabilities"
	}
	// 11135 invalid_image_data 家族（图片数据无效，Discussion #77 实测形态）。
	if isInvalidImageData(msg) {
		return "image data rejected by upstream; use a real/valid image, may need a new conversation"
	}
	switch kind {
	case ErrPromptTooLong:
		return "request context exceeds the model's limit; reduce history/message size"
	case ErrImageInvalid:
		return "image request was rejected by upstream; check image_url format and image data"
	case ErrEmptyContent:
		// 11151 空段：上游对「某条消息的 text 段是空串」判硬 400。出站前网关已补位，
		// 客户端能做的是把那条空消息删掉或换新会话——重试必然复现。
		return "request history contains an empty text block; upstream rejects it as-is — drop that message or start a new conversation"
	case ErrWafBlock:
		// 账号级 WAF 403 与 IP 级 fail-fast 同 hint：两者对客户端的动作一致
		// （等待窗口过去再试，换号/立刻重试无意义）。
		return "upstream WAF blocked the gateway; retry after the block window"
	case ErrSoftRate:
		return "rate limited by upstream; retry after reset"
	case ErrAccountFault:
		return "account-level fault at upstream (auth/quota state); the gateway will rotate or disable this account"
	case ErrSessionDead:
		return "account session expired at upstream; the account is disabled until re-login"
	case ErrHardCredit:
		// 国际版签到活动 2026-12-16 起已开放（每日 25 积分），两域都能靠下一次签到
		// 回血；其余缺口才靠充值/订阅。
		return "account credits exhausted at upstream; recover via the next daily check-in (when its reward is active) or top up"
	case ErrUpstreamBusy:
		// 6021 queue.full：渠道级容量满载。措辞明确「不是账号问题、换号无意义」，
		// 指引客户端等待后重试（SDK 指数退避天然适配）。
		return "upstream capacity is full (queue.full); this is a channel-level issue, not an account problem; retry after a short wait"
	case ErrGatewayDown:
		// 520/522/524 是网关到源站这一跳失败，换号/换 token 都不会好转。
		return "upstream gateway error (Cloudflare 5xx): the origin behind the gateway is unreachable or returned an invalid response; this is not an account problem — retry after a short wait"
	case ErrModelMissing:
		// 11102：模型 id 在上游不存在（id 大小写敏感，display name 也算不存在——
		// 实测「DeepSeek-V4.1-Flash」全池 11102，换成 id「deepseek-v4.1-flash」立刻 200）。
		// 必须点名「换号无用」，否则客户端会按旧文案换号重试，白跑一轮。
		return "model id does not exist upstream (ids are case-sensitive); copy the id from /v1/models — switching accounts will not help"
	case ErrModelBlocked:
		// 11158：该账号类型无权使用该模型——换到有权限的号（或订阅档位更高的号）真能成功。
		return "this account type is not allowed to use the model; the gateway will try accounts with permission"
	case ErrContentBlocked:
		// 措辞不含 "upstream"：content_blocked 响应有不含上游字样的既有口径
		// （handler_test 的泄漏守卫），hint 遵守同一口径。
		return "request content was rejected by content policy; adjust the prompt and retry"
	case ErrChannelRefused:
		// 11-128 是请求形态问题：官方客户端要求 messages[0] 为 system 且会话头
		// 三件套齐全。明确说「不是账号问题」，避免用户误以为号被封而反复换号。
		return "upstream channel verification rejected this request (11-128); this is a request-shape issue, not an account problem — ensure messages[0].role is system and conversation headers are present"
	case ErrBadParams:
		// 11129/11152：整颗工具定义被拒（schema 形态或工具名），换号重试必然复现。
		// 上游原文只说「工具定义不合规」，客户端看不出该改哪儿，这里点名 tools。
		// 11101（请求体畸形）不给 hint：客户端去翻自己的 schema 只会走错方向。
		if isToolSchemaRejected(msg, strings.ToLower(msg)) {
			return "the request's tool definitions were rejected by upstream (schema shape or tool name); fix or drop the offending tool — retrying as-is fails the same way"
		}
		return ""
	case ErrToolMismatch:
		// 11148：assistant 的 tool_calls 与随后的 tool 结果对不上（顺序/数量/id）。
		// 上游明示重试无效，客户端只能新建会话或修正历史。
		return "tool call history does not match its tool results (order or id); retrying as-is fails the same way — start a new conversation or fix the tool messages"
	case ErrModelParamInvalid:
		// 11133：模型供应商拒绝参数（缺/空 messages、模型不支持该能力、参数形态不符）。
		// 具体指向由上方 isModelParamInvalid 分支按「是否带图 + 模型目录能力」给出；
		// 走到这里说明上下文信息不足，只给中性提示。
		return "request parameters were rejected by the model provider; check message format and model capabilities"
	default:
		// ErrNone/ErrNotFound/ErrServer/ErrClient 等未覆盖形态：无 hint。
		return ""
	}
}

// HintContext gateway_hint 判定所需的请求侧上下文（handler 侧组装，见
// Handler.hintContext）。零值合法。
type HintContext struct {
	Model               string // 请求裸模型名（可空）
	HasImage            bool   // 请求体是否携带 image_url part
	ModelSupportsImages bool   // 模型目录 supports_images 声明（仅 ModelInCatalog 时有意义）
	ModelInCatalog      bool   // 模型目录是否收录该模型（「不支持」判定的前提）
}

// noHealthyHint 本地调度类错误（池中无健康号可用/传输层抖动，无上游原文可透传）
// 的固定 hint。不进 GatewayHint：它没有 ErrKind，是网关自己的调度事实。
const noHealthyHint = "no healthy account available in pool; check /status or retry later"

// NoHealthyAccountHint 本地调度错误的 gateway_hint（与 no_healthy_account code 配套）。
func NoHealthyAccountHint() string { return noHealthyHint }

// NoHealthyAccountHintForModel 本地调度错误的 gateway_hint，带 realm 感知。
//
// 为什么需要它：裸模型名一律按 cn 域路由（见 server.resolveModel）。池里若只有
// 另一域的账号，选号必然失败，但固定文案 "check /status" 会把人指向一个永远健康的
// 面板——池子没毛病，是请求落错了域，重试多少次结果都一样。此时直接把「该怎么写」
// 告诉客户端，比让人去翻 issue 有用。
//
// otherRealm 为空 = 另一域也没有该模型的健康号（或模型名为空），退回固定文案，
// 不对能力做任何断言。
func NoHealthyAccountHintForModel(bareModel, otherRealm string) string {
	if bareModel == "" || otherRealm == "" {
		return noHealthyHint
	}
	return `model "` + bareModel + `" is only available in the ` + otherRealm +
		` realm; retry with "` + otherRealm + `:` + bareModel + `"`
}

// FrameHintFunc 返回 SSE error 帧的 gateway_hint 判定函数（Stream 的可选参数）。
// ctxFn 惰性求值：仅在实际撞到 error 帧才调用（正常流零开销，模型目录查询
// 不会为每个成功请求触发）。
func FrameHintFunc(ctxFn func() HintContext) func(string) string {
	return func(payload string) string {
		if payload == "" || payload == "[DONE]" {
			return ""
		}
		return GatewayHint(FrameKind(payload), payload, ctxFn())
	}
}

// frameRequestCodes 首帧 error 帧里按 error.code 直接定类的请求级错误。
//
// 为什么不能只靠 message 走 Classify：帧里的业务码在 error.code 上，措辞不保证带
// 已知文案——11133 的真实措辞不含 isModelParamInvalid 的任何 marker，11151 在
// Classify 里本就只认结构化 code，11129/11152 的文案可能是英文原文、下划线形态或
// 中文 displayMsg。判不出就落普通 4xx，首帧否决照样换号、末端 503。
//
// 11101 不在内：它与图片文案共用 code，须交给 Classify 的文案优先序。
var frameRequestCodes = []struct {
	code string
	kind ErrKind
}{
	{"11115", ErrPromptTooLong},
	{"11129", ErrBadParams},
	{"11133", ErrModelParamInvalid},
	{"11135", ErrImageInvalid},
	// 11103 后端未启用：请求级（换号无用），与 Classify 的 400 分支同口径。
	{"11103", ErrModelParamInvalid},
	{"11148", ErrToolMismatch},
	{"11151", ErrEmptyContent},
	{"11152", ErrBadParams},
}

// FrameKind 从 SSE error 帧 payload 判定 ErrKind：6004 模型级限流的流式形态
// （IsModelRateLimit 对帧 JSON 直接命中）优先；其次按帧内 error.code 查请求级码表；
// 最后取帧内 error.message 走 Classify（请求级 400 口径）。判不出 → ErrNone。
func FrameKind(payload string) ErrKind {
	// 网关自己补的断流帧（StreamInterruptedPayload）：不是上游错误，不参与账号处罚，
	// 也不能被 message 关键字误判成某类上游错误。
	if payload == StreamInterruptedPayload {
		return ErrNone
	}
	if IsModelRateLimit(payload) {
		return ErrSoftRate
	}
	var f struct {
		Error struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(payload), &f) != nil {
		return ErrNone
	}
	if f.Error.Code != nil {
		code := strings.TrimSpace(fmt.Sprint(f.Error.Code))
		for _, c := range frameRequestCodes {
			if code == c.code {
				return c.kind
			}
		}
	}
	if f.Error.Message == "" {
		return ErrNone
	}
	return Classify(http.StatusBadRequest, f.Error.Message)
}

// IsModelParamInvalid 导出 11133 model_param_invalid 家族的 body 判定：11103（后端未启用）
// 等也归 ErrModelParamInvalid，但只有 11133 家族已知会偶发，调用方可用本函数区分
// 「偶发可重试」与「确定性参数拒绝」。
func IsModelParamInvalid(body string) bool { return isModelParamInvalid(body) }

// isModelParamInvalid 上游 11133 body 判定（code 11133 / extError.code=
// model_param_invalid / msg 文案家族）。子串口径：hint 是补充说明非权威分类，
// 宁宽勿漏。
func isModelParamInvalid(body string) bool {
	lower := strings.ToLower(body)
	return codeMarker(lower, "11133") ||
		strings.Contains(lower, "model_param_invalid") ||
		strings.Contains(lower, "invalid request parameters") ||
		strings.Contains(lower, "request parameters do not meet the current model requirements")
}

// isInvalidImageData 上游 11135 body 判定（code 11135 / invalid_image_data /
// "replace the image" msg 家族）。
func isInvalidImageData(body string) bool {
	lower := strings.ToLower(body)
	return codeMarker(lower, "11135") ||
		strings.Contains(lower, "invalid_image_data") ||
		strings.Contains(lower, "replace the image")
}

// codeMarker JSON code 字段命中（`"code":N` / `"code": N` / `"code":"N"` 形态，
// 与 IsModelBlocked 的 code 判定同容差口径）。lower 须为小写 body。
func codeMarker(lower, code string) bool {
	for _, v := range []string{`"code":` + code, `"code": ` + code, `"code":"` + code + `"`, `"code": "` + code + `"`, `"code":" ` + code + `"`, `"code": '` + code + `'`} {
		if strings.Contains(lower, v) {
			return true
		}
	}
	return false
}
