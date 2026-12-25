// payload.go 改写发往上游的 chat 请求体：
//  1. 强制 stream:true（上游拒绝非流式）
//  2. tool_choice 归一化（上游该字段是 string，对象形式会 400 code=11101）
//  3. image_url 归一化（上游只认 OpenAI 对象形态，字符串会 400 code=11101）
package upstream

import (
	"encoding/json"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loglv"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// reuEscape 匹配 JS 正则里的 \uXXXX / \u{XXXX} 转义：JS 合法，Go 的 RE2 没有 \u，
// 只有 \x{...}。
var reuEscape = regexp.MustCompile(`\\u\{([0-9a-fA-F]{1,6})\}|\\u([0-9a-fA-F]{4})`)

// re2Pattern 把 JS 正则里的 \u 转义译成 RE2 认的 \x{...}，并验证译后能被 RE2 编译。
//
// 为什么必须译：REA 6.9.0 给每个本地路径字段挂 `^[^\uD800-\uDFFF]*$`（lone surrogate
// 排除式），上游按 RE2 解析没有 \u 转义 → 400 code=11129「工具定义不合规」，**整颗
// tools 被拒**，客户端所有工具都用不了。单层转义的（客户端写成 JSON 字符串里的
// \ud800）经网关 JSON 往返已变成 U+FFFD、本来就能编译，不受影响；受影响的只有双层
// 转义（客户端序列化时保留了反斜杠，Go 侧拿到字面 \uD800）。
//
// 不含 \u 时原样返回 true（正常 pattern 零额外开销，也不做编译验证）；译后仍编不过
// （混了别的 RE2 不认的语法）返回 false，由调用方丢掉这条 pattern/键——丢它只是放宽
// 一条本地校验正则，留着等于让整包工具被上游否掉。
//
// 已知边界：`\\uD800`（正则里表示字面反斜杠 + "uD800"）会被当成 \u 转义处理。这种写法
// 在工具 schema 里未见实案，且译后仍能通过编译验证，故不做反向断言。
func re2Pattern(p string) (string, bool) {
	if !strings.Contains(p, `\u`) {
		return p, true
	}
	q := reuEscape.ReplaceAllStringFunc(p, func(m string) string {
		return `\x{` + strings.Trim(m[2:], "{}") + `}`
	})
	if _, err := regexp.Compile(q); err != nil {
		return "", false
	}
	return q, true
}

// PrepareBodyOpt 单 pass 改写；sanitize=false 时行为完全还原（仅强制 stream + 归一化 tool_choice）。
func PrepareBodyOpt(src []byte, sanitize bool) []byte {
	return PrepareBodyOptWithEffortsAndDefault(src, sanitize, nil, nil)
}

// PrepareBodyOptWithEfforts 在 PrepareBodyOpt 基础上按模型 supportedEfforts 降级 reasoning_effort：
// 仅当请求显式携带且模型不支持该档位时，改为 ≤请求档位的最高支持档；支持档全部高于请求档时取最低档；
// 未知模型/未知档位/未携带该字段一律透传。efforts 为 nil 表示未知（不降级）。
//
// 向后兼容封装：不传 defaultEfforts（无模型声明默认档），thinking.go 回退硬编码 high。
func PrepareBodyOptWithEfforts(src []byte, sanitize bool, efforts map[string][]string) []byte {
	return PrepareBodyOptWithEffortsAndDefault(src, sanitize, efforts, nil)
}

// PrepareBodyOptWithEffortsAndDefault 完整管线：efforts 降级 + thinking.go 按
// defaultEfforts（模型声明默认档）补档。defaultEfforts 为 nil 时与旧行为一致
// （deepseek 缺档回退硬编码 high）。
func PrepareBodyOptWithEffortsAndDefault(src []byte, sanitize bool, efforts map[string][]string, defaultEfforts map[string]string) []byte {
	return PrepareBodyOptWithRounds(src, sanitize, efforts, defaultEfforts, 0)
}

// PrepareBodyOptWithRounds 在 …WithEffortsAndDefault 之上按 keepRounds 裁剪历史：
// 只保留最近 N 轮对话（一轮 = 一条 user 消息及其后的 assistant/tool 回复），
// system 全留；keepRounds <= 0 时与 …WithEffortsAndDefault 完全一致（默认关闭）。
//
// 为什么放在这一层而不是 handler：所有出站 chat 请求（面板/后台任务/搜索）
// 都要经过 prepareBody，放这里才不会出现「网关自己发的请求不裁剪」的分叉。
func PrepareBodyOptWithRounds(src []byte, sanitize bool, efforts map[string][]string, defaultEfforts map[string]string, keepRounds int) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	obj["stream"] = true
	// 客户端侧提示字段（OpenAI SDK 常在 chat 请求里带）：上游不一定认这两个键，
	// 纯兼容清理，避免把未知字段带去撞严格校验。
	delete(obj, "store")
	delete(obj, "prompt_cache_retention")
	// max_completion_tokens → max_tokens 翻译（吸收上游 PR #116，Closes #117）：
	// OpenAI 规范里 max_tokens 已 deprecated、max_completion_tokens 是新字段；
	// DeepSeek Harness 等新客户端只发别名。WorkBuddy 上游（CN /v2 与 global
	// /console 同源）只认 max_tokens——别名透传会被上游忽略后回落默认输出上限
	// （实测 32000），长流任务被截。
	translateMaxCompletionTokens(obj)
	clampGPTMinMaxTokens(obj)
	// stream_options 仅当 body 未显式带时补 {include_usage: true}（D7）：
	// 官方 CLI 流式必发该字段，上游据此在末帧返回 usage 用量；显式带则不覆盖。
	if _, has := obj["stream_options"]; !has {
		obj["stream_options"] = map[string]any{"include_usage": true}
	}
	normalizeToolChoice(obj)
	normalizeToolPatterns(obj)
	normalizeRoles(obj)
	normalizeMessageContent(obj)
	normalizeImageURL(obj)
	dropReasoningContentParts(obj)
	// 历史裁剪先于 tool 配对：cut 落在整轮边界（user 下标）上，不会切出半个
	// tool 配对；万一客户端自己的历史本来就断了，后面四步照样兜底。
	trimHistory(obj, keepRounds)
	// tool 配对四步（见 tool_pairing.go）：早到结果回位 → 合并相邻调用 → 重排插入物 → 清孤儿。
	// 所有模型一律执行（独立于 deepseek-only 的 sanitize 开关）。这是「让请求通过」的
	// 安全网——不完整配对的 tool_calls/tool 结果会让上游对之后每条消息都返 400，
	// 必须先行剔除。
	//
	// 顺序不能换，每一步都在为下一步清障：
	//  1. reorderEarlyToolResults 必须最前——「结果排在其调用之前」的倒置只有它能修。
	//     倒置未修时 repack 会把那条早到的 tool 当普通消息直通（role != assistant），
	//     cleanup 又因两侧 id 都在判「配对完整」放行，倒置就一路带上去撞 11148。
	//  2. mergeAdjacentToolCalls 把「背靠背的两条 assistant」合成一条：前后两条都带
	//     tool_calls 的形态（部分 agent 客户端回放并行调用的报文形状），以及后一条
	//     带正文、带调用的形态（「先说一句进度，再发调用」被拆成两条），都是 deepseek
	//     系模型 11148 的正面修复。放在早到结果回位之后：夹在两条 assistant 中间的
	//     倒置 tool 已被挪走，两条调用才真的相邻，合并才有机会发生。
	//  3. repackToolResultBlocks 把插在结果中间的非 tool 消息（Codex image_resize_notice）
	//     挪到整组之后，保证同批结果在 wire 上连续；对不上本批的孤儿结果同样后移，
	//     不遮挡它后面的本批合法结果。
	//  4. cleanupOrphanToolCalls 删掉两侧缺一的孤儿、同一 call_id 的重复结果只留第一条，
	//     与前三步同口径。
	if msgs, ok := obj["messages"].([]any); ok {
		msgs, _ = reorderEarlyToolResults(msgs)
		msgs, _ = mergeAdjacentToolCalls(msgs)
		msgs, _ = repackToolResultBlocks(msgs)
		msgs, _ = cleanupOrphanToolCalls(msgs)
		// 无改动时两步都返回原 slice，这里回写等于零操作；任一步重排/删除
		// （哪怕后续步骤零改动）也必须落到 obj——不能只在「最后一步改动」时回写，
		// 否则 repack 单独生效的结果会被原 slice 覆盖丢失。
		obj["messages"] = msgs
	}
	// DeepSeek 思维链开关（见 thinking.go）：注入 thinking.type=enabled + 缺档补默认档。
	// 先于 normalizeReasoningEffort 执行：补入的默认档也要走既有降级管线，
	// 模型不支持默认档时自动落到 ≤ 默认档的最高支持档（不出站不合规档位）。
	modelName, _ := obj["model"].(string)
	injectThinking(obj, lookupDefaultEffort(defaultEfforts, modelName))
	normalizeReasoningEffort(obj, efforts)
	// 输出预算下限（见 output_budget.go）：客户端既要高档位思考、又把 max_tokens 给得
	// 比「这一档的思考都装不下」还小时，抬到该档下限。客户端不可能知道模型的思考要花
	// 多少，这个组合错误只能由网关修；抬的是上限不是目标长度，模型写完照样停。
	if effort := effectiveEffort(obj); effort != "" {
		var modelCap int64
		if modelName != "" {
			if c, ok := MaxOutputTokensListing(modelName, 0); ok {
				modelCap = c
			}
		}
		ensureMinOutputBudget(obj, effort, modelCap)
	}
	// DeepSeek 多轮一致性：assistant 消息带 reasoning 痕迹时回填 reasoning_content
	// （requiresReasoningContentOnAssistantMessages，见 thinking.go）。
	backfillReasoningContent(obj)
	// 出站前最后一道形状检查，两条都是「不可自愈的 400」：
	//   - 空 text 段（11151）：客户端重试只会重放同一段历史，换号也救不回来；
	//   - reasoning 镜像：Kimi/GLM/MiniMax 等按 `reasoning` 读历史，只看
	//     reasoning_content 的话它们的多轮一致性校验会挂。
	// 必须在上面的 backfill 之后再补：backfill 会把 reasoning 补成占位/副本，镜像
	// 只认「非空的 reasoning_content」，顺序反了会把占位当成已有值。
	if msgs, ok := obj["messages"].([]any); ok {
		guardEmptyTextParts(msgs)
	}
	mirrorUpstreamReasoning(obj)
	if sanitize {
		if msgs, ok := obj["messages"].([]any); ok {
			sanitizeMessages(msgs)
		}
		// tools 是客户端自带的能力声明，描述由客户端作者撰写，同样会带身份句
		// （上游 issue #395：只洗 messages 时整段工具描述原样出站）。
		sanitizeTools(obj["tools"])
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

// trimHistory 只保留最近 keep 轮对话：一轮 = 一条 user 消息，连同其后的
// assistant/tool 回复。更早的整轮丢弃——长会话的输入 token 几乎全在这里。
//
// 三条约束：
//   - system 消息一条不删（协议与人格，删了上游要么 400 要么人格丢失）；
//     cut 之前出现的 system 也提到前面保留（客户端把 system 插在中间的情况）。
//   - cut 只落在 user 下标上，保留段开头永远不是 tool 结果——不会切出半个
//     tool 配对（配不成对上游直接 400）。
//   - keep <= 0 时不动 body（默认关闭，与没有这个功能完全一致）。
func trimHistory(obj map[string]any, keep int) {
	if keep <= 0 {
		return
	}
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	users := make([]int, 0, 8)
	for i, m := range msgs {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "user" {
			users = append(users, i)
		}
	}
	if len(users) <= keep {
		return
	}
	cut := users[len(users)-keep]
	kept := make([]any, 0, len(msgs)-cut+4)
	for _, m := range msgs[:cut] {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "system" {
			kept = append(kept, m)
		}
	}
	obj["messages"] = append(kept, msgs[cut:]...)
}

// translateMaxCompletionTokens 把 OpenAI 别名 max_completion_tokens 翻译为上游
// 认的 max_tokens（吸收上游 PR #116）。规则：显式 max_tokens 优先（别名只删）；
// 别名非正数值（0/null/负数）不翻译（0/null 语义是「未设置」，负数是非法值，
// 翻译等于把垃圾搬进 max_tokens）；非数值别名（字符串等畸形）不翻译（原样
// 透传由上游报 11101 参数错）。两域同口径：CN /v2 与 global /console 是同一套
// API，翻译不分 realm。
func translateMaxCompletionTokens(obj map[string]any) {
	alias, has := obj["max_completion_tokens"]
	delete(obj, "max_completion_tokens") // 无论翻译与否，别名一律删（减少 body 体积与排障噪音）
	if !has {
		return
	}
	if _, explicit := obj["max_tokens"]; explicit {
		return // 显式 max_tokens 优先：别名只删不译
	}
	// json.Unmarshal 数字 → float64（整数去整后回写，避免 1.28e5 科学计数法/小数
	// 尾巴进上游 body）；其他数值类型防御性兼容（int 家族——手构造 map 的调用方）。
	switch v := alias.(type) {
	case float64:
		if v > 0 && v == float64(int64(v)) {
			obj["max_tokens"] = int64(v)
		}
	case int64:
		if v > 0 {
			obj["max_tokens"] = v
		}
	case int:
		if v > 0 {
			obj["max_tokens"] = int64(v)
		}
	}
}

// gptMinMaxTokens GPT 系上游接受的 max_tokens 下限。
const gptMinMaxTokens = 16

// clampGPTMinMaxTokens 把 GPT 系模型过小的 max_tokens 抬到下限。
//
// 背景：上游 GPT 系（实测 gpt-6-sol / gpt-6-luna / gpt-5.6-sol）对 max_tokens < 16
// 一律 400 code=11133 model_param_invalid（15 拒、16 过，同号同 body 对照）；hy4 等
// 非 GPT 模型无此限制。Claude Code 切模型时发 max_tokens 极小的探针，全号轮转同样
// 被拒 → 客户端 503，模型永远切不过去。账号与 body 其余部分无关，换号无用，只能
// 在发送前修。抬到下限只放宽输出上限、不改语义；未携带字段 / 非数值 / 已达下限一律不动。
func clampGPTMinMaxTokens(obj map[string]any) {
	model, _ := obj["model"].(string)
	if !strings.Contains(strings.ToLower(model), "gpt-") {
		return
	}
	var v int64
	switch n := obj["max_tokens"].(type) {
	case float64:
		v = int64(n)
	case int64:
		v = n
	case int:
		v = int64(n)
	default:
		return
	}
	if v < gptMinMaxTokens {
		obj["max_tokens"] = int64(gptMinMaxTokens)
		log.Printf("max_tokens clamped model=%s %d -> %d", model, v, gptMinMaxTokens)
	}
}

// effortRank 档位从低到高。
var effortRank = map[string]int{"off": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6}

// normalizeReasoningEffort 按模型 supportedEfforts 降级 reasoning_effort（snake/camel 双字段兼容）。
//   - 请求档位模型支持 → 原样透传
//   - 请求档位不支持 → 改为 ≤请求档位的最高支持档（降级）
//   - 支持档全部高于请求档 → 取最低支持档（偏离最小）
//   - 未知模型/未知档位/未携带字段/模型未缓存 → 一律透传
func normalizeReasoningEffort(obj map[string]any, efforts map[string][]string) {
	model, _ := obj["model"].(string)
	if model == "" {
		return
	}
	// off/none/disabled 是「关闭思考」的表达，不是可降级的档位：没有模型声明 off
	// 档位，不截住就会被就近降级成最弱正档（客户端要关闭，网关却给它开了最弱
	// 的思考）。deepseek 的关闭形态由 injectThinking 写成 thinking.type=disabled，
	// 非 deepseek 则只清掉这个非法档位值（上游只认自己的档位表）。
	if effortValueOff(obj) {
		delete(obj, "reasoning_effort")
		delete(obj, "reasoningEffort")
		return
	}
	key := ""
	if _, present := obj["reasoning_effort"]; present {
		key = "reasoning_effort"
	} else if _, present := obj["reasoningEffort"]; present {
		key = "reasoningEffort"
	} else {
		return
	}
	reqStr, ok := obj[key].(string)
	if !ok {
		return
	}
	reqStr = strings.TrimSpace(strings.ToLower(reqStr))
	if _, known := effortRank[reqStr]; !known {
		return
	}
	best, changed := ResolveEffort(model, reqStr, efforts)
	if !changed {
		return
	}
	obj[key] = best
	if effortRank[strings.ToLower(strings.TrimSpace(best))] > effortRank[reqStr] {
		loglv.Debugf("reasoning_effort floored model=%s %s -> %s", model, reqStr, best)
	} else {
		log.Printf("reasoning_effort downgraded model=%s %s -> %s", model, reqStr, best)
	}
}

// ResolveEffort 按模型 supportedEfforts 把请求档位解析为实际生效档位。
// 与 normalizeReasoningEffort 共用同一套规则（唯一口径，防止「日志算出来的
// 档位」与「真正写进出站 body 的档位」分叉）：
//   - 请求档位受支持 → 原样返回（changed=false）
//   - 请求档位不支持 → ≤请求档位的最高支持档
//   - 支持档全部高于请求档 → 最低支持档
//   - 未知模型 / 未知档位 / 空 supportedEfforts → 原样返回
func ResolveEffort(model, requested string, efforts map[string][]string) (string, bool) {
	reqStr := strings.TrimSpace(strings.ToLower(requested))
	if reqStr == "" || len(efforts) == 0 {
		return requested, false
	}
	supported, ok := efforts[model]
	if !ok || len(supported) == 0 {
		return requested, false
	}
	reqIdx, known := effortRank[reqStr]
	if !known {
		return requested, false
	}
	best, bestIdx := "", -1
	for _, s := range supported {
		idx, k := effortRank[strings.TrimSpace(strings.ToLower(s))]
		if k && idx <= reqIdx && idx > bestIdx {
			best, bestIdx = s, idx
		}
	}
	if best != "" {
		if strings.EqualFold(best, reqStr) {
			return requested, false
		}
		return best, true
	}
	lowest, lowestIdx := "", 1<<30
	for _, s := range supported {
		idx, k := effortRank[strings.TrimSpace(strings.ToLower(s))]
		if k && idx < lowestIdx {
			lowest, lowestIdx = s, idx
		}
	}
	if lowest != "" && !strings.EqualFold(lowest, reqStr) {
		return lowest, true
	}
	return requested, false
}

// normalizeRoles 把 messages 里的 developer 角色归一为 system。
//
// 背景：上游对 messages 的 role 字段做白名单校验，developer 不在白名单内，
// 命中即 HTTP 400 code=11128。developer 是 OpenAI 新规范里 system 的别名
// （Codex / Cursor 等新客户端用它承载 system 级指令），改写为 system 不丢语义。
//
// 此归一化是「协议兼容」（补上游 role 白名单），不是「内容脱敏」，
// 因此有意与 SanitizeFingerprints / sanitize 参数解耦：即使 sanitize=false 也照常归一。
//
// 只认 developer 这一个值：其余 role（system/user/assistant/tool/任意未知值）一律原样保留，
// 不合并、不重排、不删除任何消息（上游对多 system 的行为尚未实测，合并会引入新变量）。
func normalizeRoles(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for i, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role, ok := msg["role"].(string)
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(role), "developer") {
			msg["role"] = "system"
			log.Printf("role normalized developer->system idx=%d", i)
		}
	}
}

// normalizeMessageContent 把「无内容」的 messages[].content 归一为空串。
//
// 上游只认 content:"" 这一种「无内容」写法：JSON null、缺字段、空数组 [] 一律
// 400 param is invalid，且报错看着像「模型坏了」——换号重试无效，客户端重放
// 同一段历史永远 400。带 tool_calls 的 assistant 本可省 content（上游放行），但
// 补 "" 同样 200，不分角色。非空数组（多模态 parts）、字符串与其他形态原样；
// messages 整体为空不在此兜。
func normalizeMessageContent(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for _, rawMsg := range msgs {
		msg, ok := rawMsg.(map[string]any)
		if !ok {
			continue
		}
		c, has := msg["content"]
		if !has || c == nil {
			msg["content"] = ""
			continue
		}
		if parts, ok := c.([]any); ok && len(parts) == 0 {
			msg["content"] = ""
		}
	}
}

// normalizeImageURL 兼容 OpenAI chat 多模态内容的两种 image_url 写法。
//
// OpenAI Chat Completions 规范使用对象形态 {"url":"...","detail":"..."}，
// 部分客户端（以及 Responses -> Chat 转换器）会发送字符串形态 "data:..." 或
// "https://..."。WorkBuddy 上游只接受对象形态，字符串会返回 400 code=11101
// "cannot unmarshal string into ... ImageContent"。
//
// 这里只做形状转换：字符串转 {"url": 原值}；已有对象及其中 url/detail/mime_type
// 原样保留；空字符串、缺失值、对象内非法 url 一律不补默认值，让上游返回真实错误。
func normalizeImageURL(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for _, rawMsg := range msgs {
		msg, ok := rawMsg.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok || part["type"] != "image_url" {
				continue
			}
			imageURL, ok := part["image_url"].(string)
			if !ok || imageURL == "" {
				continue
			}
			part["image_url"] = map[string]any{"url": imageURL}
		}
	}
}

// dropReasoningContentParts 剔除 chat content 数组里的 reasoning_text / reasoning 片段。
//
// Codex 只走 /v1/responses：new-api 的 responses→chat 转换器
// （openai_responses_to_openai_chat_completions）会把助手历史里的思考片段原样透传进
// /v1/chat/completions。上游 content 类型白名单不含 reasoning_text，命中即 HTTP 400
// code=11101 "unsupported content type at index 0: reasoning_text"。
//
// 思考片段只是模型私有推理，下游续写不需要，剔除无副作用：
//   - 删除 type 为 reasoning_text / reasoning 的片段（TrimSpace 后比较）
//   - 若删除后 content 为空且该消息无 tool_calls，整条消息一并删除
func dropReasoningContentParts(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	out := make([]any, 0, len(msgs))
	for _, rawMsg := range msgs {
		msg, ok := rawMsg.(map[string]any)
		if !ok {
			out = append(out, rawMsg)
			continue
		}
		parts, ok := msg["content"].([]any)
		if !ok {
			out = append(out, rawMsg)
			continue
		}
		kept := make([]any, 0, len(parts))
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok {
				kept = append(kept, rawPart)
				continue
			}
			ptype, _ := part["type"].(string)
			if strings.TrimSpace(ptype) == "reasoning_text" || strings.TrimSpace(ptype) == "reasoning" {
				continue
			}
			kept = append(kept, rawPart)
		}
		if len(kept) == 0 {
			if _, hasToolCalls := msg["tool_calls"]; !hasToolCalls {
				continue
			}
		}
		msg["content"] = kept
		out = append(out, rawMsg)
	}
	obj["messages"] = out
}

// consoleSystemFallback 兜底 system 正文：只写行为约定，**不声明身份**。
//
// 上游的判据只是「首条必须是 system」，正文不参与校验。写 "You are a helpful
// assistant." 等于网关自己往对话里插一句身份声明，与客户端 harness 自带的人设并列时
// 会被模型当成外部注入而拒绝执行（upstream issue #187）。这里只声明行为与语言。
const consoleSystemFallback = "Follow the user's instructions and respond in the user's language."

// ensureConsoleSystem global realm 兜底 system 注入（吸收 PR #45，防 console 域上游 code 11-128）：
// 首条消息非 system 时在 messages 最前补一条 fallback system（"You are a helpful assistant."）。
// 仅对 global 请求调用（CN 现状不动；即使首条就是 system 也不重复注入）。
// body 不可解析时原样返回（与 prepareBody 语义一致：坏 body 不在这里二次错误化）。
func ensureConsoleSystem(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return body
	}
	first, ok := msgs[0].(map[string]any)
	if ok {
		if role, _ := first["role"].(string); strings.EqualFold(strings.TrimSpace(role), "system") {
			return body // 首条已是 system：不注入
		}
	}
	obj["messages"] = append([]any{map[string]any{"role": "system", "content": consoleSystemFallback}}, msgs...)
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// normalizeToolChoice 按上游 Go struct（string 类型）改写 OpenAI tool_choice。
//   - "none"            → 删 tool_choice + 删 tools/functions
//   - {"type":"none"}   → 同上
//   - {"type":"auto"/"required"} → 字符串 "auto"/"required"
//   - {"type":"function","function":{"name":"x"}} → 字符串 "x"
//   - 其他对象/非标量 → 删 tool_choice
func normalizeToolChoice(obj map[string]any) {
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	switch v := tc.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		switch typ {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			obj["tool_choice"] = typ
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = v["name"].(string)
			}
			if name = strings.TrimSpace(name); name != "" {
				obj["tool_choice"] = name
			} else {
				obj["tool_choice"] = "auto"
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

// normalizeToolPatterns 归一化 tools 子树里 pattern 的非标准转义 `\_`（→ `_`）。
//
// 上游对 tools[].function.parameters 做严格 JSON Schema/正则文法校验，pattern 含
// `\_`（转义的字面量下划线）会整体拒收：400 code=11129 invalid_function_call_
// parameters（displayMsg「工具定义不合规」）。`\_` 不是任何正则文法的合法转义，
// 但所有主流引擎（RE2/PCRE/JS Annex B）都宽容地视为 `_` 本身——上游校验器比它们
// 全部更严（对照 V8 严格文法 u 标志，唯一同样拒绝的实现）。实案：ZCode 的 exa 插件
// agent_run 工具 runId/previousRunId 带 `^agent\_run\_`，deepseek 系全家确定性 400
// → 网关侧归 ErrClient 只换号不罚但喂连败计数 → 轮转烧满 5 连败触发连败降权、
// 客户端 503（2026-09-29/30 两次实案）。schema 级拒绝换账号无用，只能在发送前修。
//
// 归一无损：`\_` 与 `_` 在所有引擎匹配语义相同（各引擎实测 + 上游对照探针：归一后
// 200），工具方功能不变。只动 tools 子树（pattern 值 + patternProperties 键）；
// 消息正文里的 `\_`（如 Windows 路径 C:\_x）不碰。其余非标转义（`\:` 等）未证实
// 触发，不扩面——有实案再议。独立于 sanitize 开关：这是「让请求通过」，不是脱敏。
func normalizeToolPatterns(obj map[string]any) {
	rawTools, ok := obj["tools"].([]any)
	if !ok {
		return
	}
	for _, raw := range rawTools {
		tool, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// OpenAI 形态 tools[].function.parameters；裸 tools[].parameters 兼容。
		if fn, ok := tool["function"].(map[string]any); ok {
			normalizeSchemaTree(fn["parameters"])
		}
		normalizeSchemaTree(tool["parameters"])
	}
}

// schemaContainerKeys 容器级关键字：其值是「名字 → 子 schema」的 map（properties /
// patternProperties / $defs / definitions / dependentSchemas），或「属性名列表 / 子 schema」
// 的 dependentRequired / dependencies。容器自身的键是客户端声明的**名字**，绝不能当 schema
// 关键字判定，递归只下探子 schema。不当容器处理时，属性名叫 type / items 的条目会被当成
// 关键字改写（dependentRequired:{"items":["type"]} 里的 "type" 会被换成 {"type":"string"}）。
var schemaContainerKeys = map[string]bool{
	"properties":        true,
	"patternProperties": true,
	"$defs":             true,
	"definitions":       true,
	"dependentSchemas":  true,
	"dependentRequired": true,
	"dependencies":      true,
}

// schemaDataKeys 取值是**数据**而不是 schema 的关键字：default / const / enum / example(s)
// 里的对象就是客户端声明的取值本身，里面出现 type、pattern 也只是数据。递归进这些值等于
// 改写模型看到的默认值、常量与枚举项（default {"type":"str"} 被改成 "string"）。
var schemaDataKeys = map[string]bool{
	"default":  true,
	"const":    true,
	"enum":     true,
	"example":  true,
	"examples": true,
}

// 三组关键字的取值类型同样被上游按强类型反序列化校验，类型不符即 400 code=11129
// （displayMsg「工具定义不合规」）。实测形态（每个样本只带一处缺陷）：
//
//	minimum:"1"                  → 400 11129   minimum:1                  → 200
//	uniqueItems:"true"           → 400 11129   uniqueItems:true           → 200
//	description:123              → 400 11129   description:"x"            → 200
//	enum:"x"                     → 400 11129   enum:["x"]                 → 200
//	additionalProperties:"false" → 400 11129   additionalProperties:false → 200
//
// 弱类型客户端（Python dict、PHP array、手写 JSON 模板）序列化出来就是这些形状；同一实测
// 里联合类型 type:["string","null"]、oneOf、嵌套 $ref + $defs、items:{} 全部 200，所以
// 这里只纠这三组与 additionalProperties / enum，不扩面。
var schemaNumberKeys = []string{
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties",
}

var schemaBoolKeys = []string{"uniqueItems", "deprecated", "readOnly", "writeOnly"}

var schemaStringKeys = []string{"description", "title", "format", "pattern"}

// coerceSchemaKeywords 把三组关键字的取值纠成上游能接受的基本类型；纠不动就删键——
// 留着一个非法值等于保证整颗工具必然 400，删掉只是丢掉一条约束或注释。
func coerceSchemaKeywords(n map[string]any) {
	for _, k := range schemaNumberKeys {
		if v, ok := n[k]; ok {
			if num, ok := schemaNumber(v); ok {
				n[k] = num
			} else {
				delete(n, k)
			}
		}
	}
	for _, k := range schemaBoolKeys {
		if v, ok := n[k]; ok {
			if b, ok := schemaBool(v); ok {
				n[k] = b
			} else {
				delete(n, k)
			}
		}
	}
	for _, k := range schemaStringKeys {
		if v, ok := n[k]; ok {
			if _, isStr := v.(string); !isStr {
				delete(n, k)
			}
		}
	}
	// additionalProperties 既可以是布尔也可以是子 schema：只有非 map 的才纠成布尔。
	if v, ok := n["additionalProperties"]; ok {
		if _, isSchema := v.(map[string]any); !isSchema {
			if b, ok := schemaBool(v); ok {
				n["additionalProperties"] = b
			} else {
				delete(n, "additionalProperties")
			}
		}
	}
	// enum / examples 必须是数组；标量形态一律删（缺 enum 不影响工具可用）。
	for _, k := range []string{"enum", "examples"} {
		if v, ok := n[k]; ok {
			if _, isList := v.([]any); !isList {
				delete(n, k)
			}
		}
	}
}

// schemaNumber 纠数值关键字：数字原样，纯数字字符串转数值，其余（bool / 对象 / NaN /
// Infinity）判非法。encoding/json 解出来的数字一律 float64。
func schemaNumber(v any) (any, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	}
	return nil, false
}

// schemaBool 纠布尔关键字：bool 原样，"true"/"false" 转义，其余判非法。
func schemaBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

// normalizeSchemaTree 递归归一化工具参数 schema 树：
//  0. 关键字取值类型纠偏（见 coerceSchemaKeywords）先行：纠不动的键已被删，后续只看合法值；
//  1. 剔除值为 nil 的关键字（description:null 等让上游强类型反序列化直接报 11129），
//     数据关键字（default / const / enum / example(s)）的 null 保留（const:null 有意义）；
//  2. pattern 值与 patternProperties 键里的 `\_` → `_`、JS `\uXXXX` → RE2 `\x{...}`
//     （patternProperties 的键也是正则；map 键不可原地改，有改动时重建该层）；
//  3. 只有 enum、没有 type 的属性补上可无损推断的类型（见 inferEnumType）；
//  4. 递归：容器只下探子 schema，数据关键字整体跳过，其余按 schema 处理。
func normalizeSchemaTree(node any) {
	switch n := node.(type) {
	case map[string]any:
		coerceSchemaKeywords(n)
		for k, v := range n {
			if v == nil && !schemaDataKeys[k] {
				delete(n, k)
			}
		}
		if p, ok := n["pattern"].(string); ok {
			p = strings.ReplaceAll(p, `\_`, `_`)
			if fixed, ok := re2Pattern(p); ok {
				n["pattern"] = fixed
			} else {
				delete(n, "pattern")
			}
		}
		if props, ok := n["patternProperties"].(map[string]any); ok {
			rebuilt := false
			fixed := make(map[string]any, len(props))
			for k, v := range props {
				nk := strings.ReplaceAll(k, `\_`, `_`)
				p, ok := re2Pattern(nk)
				if !ok {
					// 编不过的正则键留着等于整颗 schema 被上游否掉，丢掉这条约束。
					rebuilt = true
					continue
				}
				if p != k {
					rebuilt = true
				}
				fixed[p] = v
			}
			if rebuilt {
				n["patternProperties"] = fixed
			}
		}
		// enum 缺 type：Kimi 系对参数 schema 严格校验，直接 400 11133「Invalid request
		// parameters」——同一个模型对带这类 schema 的客户端等于全废。类型能无损推断就补上，
		// 推断不出来（混合标量/含 null）保持原样，让上游按原语义报错，不猜。
		if _, hasType := n["type"]; !hasType {
			if e, ok := n["enum"].([]any); ok && len(e) > 0 {
				if t := inferEnumType(e); t != "" {
					n["type"] = t
				}
			}
		}
		for k, v := range n {
			if schemaDataKeys[k] {
				continue
			}
			if schemaContainerKeys[k] {
				switch c := v.(type) {
				case map[string]any:
					for _, sub := range c {
						normalizeSchemaTree(sub)
					}
				case []any:
					// dependentRequired 的数组值是属性名（字符串），不是 schema。
					for _, sub := range c {
						if _, isMap := sub.(map[string]any); isMap {
							normalizeSchemaTree(sub)
						}
					}
				}
				continue
			}
			normalizeSchemaTree(v)
		}
	case []any:
		for _, v := range n {
			normalizeSchemaTree(v)
		}
	}
}

// inferEnumType 从 enum 取值推断 JSON Schema 类型；推不出唯一类型时返回空（不改写）。
// 数字经 encoding/json 解出来一律是 float64，故按「全为整数值」区分 integer / number。
func inferEnumType(values []any) string {
	var strs, nums, ints, bools int
	for _, v := range values {
		switch x := v.(type) {
		case string:
			strs++
		case bool:
			bools++
		case float64:
			nums++
			if x == math.Trunc(x) {
				ints++
			}
		default:
			return "" // null / 对象 / 数组：类型不唯一，不猜
		}
	}
	n := len(values)
	switch {
	case strs == n:
		return "string"
	case bools == n:
		return "boolean"
	case nums == n && ints == n:
		return "integer"
	case nums == n:
		return "number"
	}
	return ""
}
