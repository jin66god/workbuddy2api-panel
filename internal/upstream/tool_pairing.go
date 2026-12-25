// tool_pairing.go 出站请求体的孤儿 tool_call↔tool 配对清理 + tool 结果块重排 + 早到结果回位
// （吸收参考仓库 sse.ts:91-123 resolveToolPairing 语义，适配网关的 OpenAI wire 消息形态）。
//
// 背景：OpenAI 兼容协议要求带 tool_calls 的 assistant 消息，其每一个 tool_call id
// 都必须有对应的一条 role:tool 结果消息；反之 role:tool 消息也必须有对应的前置
// tool_call。缺任一侧，上游都会以 HTTP 400 拒绝整个请求。
//
// 工具执行失败时（参数非法、超时、工具不存在……）客户端会把 assistant 的 tool_calls
// 持久化进会话历史，却写不回结果消息。这条坏历史随后被每次请求原样重放——上游对之后
// 每一条用户消息都返回 400，整条会话报废。网关是最后一道防线：发出请求前剔除无法配对
// 的条目让会话自愈，宁可丢一轮工具上下文，也好过整条会话死亡。
package upstream

import "strings"

// reorderEarlyToolResults 把「早于其声明」的 role:tool 结果挪到对应 assistant
// (tool_calls) 之后，保证 wire 上永远是「调用在前、结果在后」。
//
// 背景：OpenAI 兼容协议按位置配对——tool 结果必须出现在声明它的 assistant 之后。
// 有些客户端会把顺序写反：Codex 经 cc-switch 类本地代理转发 /v1/responses 时，
// input 里 function_call_output 排在 function_call 之前；适配器按输入顺序拼接，
// 于是出站就是 tool(c0) 在前、assistant(tool_calls c0) 在后，上游判 11148
// tool_call_sequence_broken 并顶死整条会话，换号无效。
//
// 既有的两步都盖不住这一种倒置：repack 只从 role==assistant 起始处理，前面那条
// 早到的 tool 被当普通消息直通、原样留在原地；cleanup 因两侧 id 都在，判「配对完整」
// 放行。所以这一步必须排在配对管线最前（见 payload.go 的调用顺序）。
//
// 只调顺序、不改内容：call id 在一次请求内唯一，重排无损，工具语义与结果正文都
// 原样保留。落点是所属 assistant 之后、其后连续 tool 结果之后（与 repack 同口径）：
// 正常顺序的结果先出，早到的那几条补在同批末尾，同批内原相对顺序保持不变。
//
// 边界：
//   - 同一 id 被多条 assistant 声明时跟最后一次声明走（与 cleanupOrphanToolCalls 的
//     对称裁剪口径一致）；
//   - 找不到声明者的孤儿结果不动，交给 cleanupOrphanToolCalls 删；
//   - 本来顺序就对的请求零改动零分配（返回原 slice 与 false）。
func reorderEarlyToolResults(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	// ① 记录每个 tool_call id 的声明位置。
	declAt := make(map[string]int)
	for i, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok || m["role"] != "assistant" {
			continue
		}
		tcs, ok := m["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, tci := range tcs {
			tc, ok := tci.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := tc["id"].(string); id != "" {
				declAt[id] = i
			}
		}
	}
	if len(declAt) == 0 {
		return messages, false
	}
	// ② 标出「结果早于声明」的下标。
	early := make([]bool, len(messages))
	anyEarly := false
	for i, raw := range messages {
		m, ok := raw.(map[string]any)
		if !ok || m["role"] != "tool" {
			continue
		}
		id, _ := m["tool_call_id"].(string)
		if j, ok := declAt[id]; ok && j > i {
			early[i] = true
			anyEarly = true
		}
	}
	if !anyEarly {
		return messages, false
	}
	// ③ 按声明下标归组；正序遍历即保持同批结果的原相对顺序。
	group := make(map[int][]any, len(declAt))
	for i, raw := range messages {
		if !early[i] {
			continue
		}
		m, _ := raw.(map[string]any)
		id, _ := m["tool_call_id"].(string)
		j := declAt[id]
		group[j] = append(group[j], raw)
	}
	// ④ 重建序列：遇到声明者先把它的那批早到结果挂起，等结果区结束（下一条非 tool
	// 消息）再落地，避免插到同批正常结果之间。
	out := make([]any, 0, len(messages))
	var pending []any
	flush := func() {
		if len(pending) == 0 {
			return
		}
		out = append(out, pending...)
		pending = nil
	}
	for i, raw := range messages {
		if early[i] {
			continue // 早到的结果不在此处落地
		}
		role := ""
		if m, ok := raw.(map[string]any); ok {
			role, _ = m["role"].(string)
		}
		if len(pending) > 0 && role != "tool" {
			flush()
		}
		out = append(out, raw)
		if g, ok := group[i]; ok {
			pending = g
		}
	}
	flush()
	return out, true
}

// repackToolResultBlocks 把插在 assistant.tool_calls 与其 tool 结果之间的非 tool 消息
// 挪到整组之后，保证同一批 tool_call 的结果在 wire 上连续。
//
// 背景：Codex 的 image_resize_notice 特性会把 <image_resize_notice> 作为一条
// developer/system 消息插在 tool 输出后面。并行调用时它插在两份 tool 结果中间：
//
//	assistant tool_calls=[c00 c01]
//	tool c00
//	developer <image_resize_notice>   <- 插在中间
//	tool c01
//
// OpenAI 兼容协议要求 tool 结果紧跟 assistant，中间插任何消息都算配对断裂，上游判
// 11148（tool_call_sequence_broken）并顶死整条会话。这里只调顺序、不改内容：
//
//	assistant tool_calls=[c00 c01] | tool c00 | X | tool c01
//	→ assistant tool_calls=[c00 c01] | tool c00 | tool c01 | X
//
// 结果顺序保持不变（同批 tool_call 的原相对顺序 = 结果顺序），不引入新的顺序敏感
// 问题。无插入消息时零改动零分配（返回原 slice）。
func repackToolResultBlocks(messages []any) ([]any, bool) {
	if len(messages) < 3 {
		return messages, false
	}
	out := make([]any, 0, len(messages))
	changed := false
	i := 0
	for i < len(messages) {
		m, ok := messages[i].(map[string]any)
		if !ok || m["role"] != "assistant" {
			out = append(out, messages[i])
			i++
			continue
		}
		tcs, hasCalls := m["tool_calls"].([]any)
		if !hasCalls || len(tcs) == 0 {
			out = append(out, messages[i])
			i++
			continue
		}
		want := map[string]bool{}
		for _, tci := range tcs {
			if tc, ok := tci.(map[string]any); ok {
				if id, _ := tc["id"].(string); id != "" {
					want[id] = true
				}
			}
		}
		// 收集紧随其后（允许被其他消息打断）的同批 tool 结果，按原相对顺序。
		out = append(out, messages[i])
		i++
		var results []any
		var between []any
		sawNonTool := false
		for i < len(messages) {
			mm, ok := messages[i].(map[string]any)
			if !ok {
				break
			}
			role, _ := mm["role"].(string)
			if role == "tool" {
				id, _ := mm["tool_call_id"].(string)
				if !want[id] {
					// 孤儿结果（对不上本批任何调用）：暂存待后移，**不能 break** ——
					// 它后面可能还有本批的合法结果，break 会让那些结果永久停在原位、
					// 中间夹着插入物，出站照样 11148（实测：tool(c0) | user | tool(c1)
					// 里的 user 被夹在两份结果之间）。孤儿本身稍后由
					// cleanupOrphanToolCalls 整条删除，这里只保证它不遮挡后续结果。
					between = append(between, messages[i])
					sawNonTool = true
					i++
					continue
				}
				results = append(results, messages[i])
				if sawNonTool {
					changed = true
				}
				i++
				continue
			}
			// 下一组 assistant.tool_calls 是新的组头，绝不能当插入物吞掉：一旦被收进
			// between，它永远不再被外层循环当作组头处理，它自己那批结果也就永远得不
			// 到重排（真实会话 msg[181] 正是这样漏掉的）。必须 break 交还外层循环。
			if role == "assistant" {
				if next, _ := mm["tool_calls"].([]any); len(next) > 0 {
					break
				}
			}
			if len(results) == 0 && role == "user" {
				// 轮次边界：本批连一条结果都还没收到就遇到用户消息，说明这批调用
				// 没结果（或结果在别处）；不再往后扫，保持原顺序交
				// cleanupOrphanToolCalls。跨轮 tool_call_id 会复用，继续扫会把下一轮
				// 的东西算进本批。
				break
			}
			// 还没收到首条结果时遇到 system 等插入消息（PreToolUse hook 注入的
			// developer 经 normalizeRoles 归一化成 system）不能提前 break —— 否则
			// 首条 tool 结果之前的插入物永远留在原位，出站 assistant → system → tool
			// 被判 11148。先记进 between，等本批结果收齐后一起后移；若最终一条结果
			// 也没有，between 原样落在原位、changed 保持 false。
			// 同批结果尚未收齐时，中间消息视为插入物，暂存待后移。
			between = append(between, messages[i])
			sawNonTool = true
			i++
		}
		out = append(out, results...)
		out = append(out, between...)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// cleanupOrphanToolCalls 剔除无法配对的 tool_call 与 tool 结果（所有模型，独立于
// deepseek-only 的 sanitize 开关）。语义对齐参考仓库 resolveToolPairing：
//
//   - 收集全线 role:tool 消息的 tool_call_id（结果集）与 assistant.tool_calls[].id（调用集）；
//   - 一批 assistant.tool_calls 按 keepCalls 对称裁剪：只留有结果配对的调用（部分保留
//     不会留下无结果的 tool_call），过滤后为空才删掉整个 tool_calls 键；
//   - role:tool 只在对应 tool_call 被保留时才保留，否则删除整条消息；
//   - 无任何工具流量 → 原 slice 原样返回，changed=false（零分配零改动）。
//
// 这是「让请求通过」的安全网：只要存在合法配对就整段保留这些字段，绝不吞掉正确配对。
// 返回清理后的 slice（无改动时等于原 slice，勿依赖其是否新分配）及是否发生删除。
func cleanupOrphanToolCalls(messages []any) ([]any, bool) {
	if len(messages) == 0 {
		return messages, false
	}
	callIDs := map[string]bool{}
	resultIDs := map[string]bool{}
	nameBadIDs := map[string]bool{}
	hasTraffic := false
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		switch msg["role"] {
		case "tool":
			if id, ok := msg["tool_call_id"].(string); ok && id != "" {
				resultIDs[id] = true
				hasTraffic = true
			}
		case "assistant":
			if tcs, ok := msg["tool_calls"].([]any); ok {
				for _, tci := range tcs {
					tc, ok := tci.(map[string]any)
					if !ok {
						continue
					}
					if id, ok := tc["id"].(string); ok && id != "" {
						callIDs[id] = true
						if toolCallNameEmpty(tc) {
							nameBadIDs[id] = true
						}
						hasTraffic = true
					}
				}
			}
		}
	}
	if !hasTraffic {
		return messages, false
	}
	// keepCalls：调用 id 是否双侧齐全（调用存在且结果存在）。重复 id 与乱序均按集合处理。
	//
	// 追加否决条件：function.name 为空（含纯空白）的调用一律不保留。上游对这类
	// 条目直接判 11133 model_param_invalid（tool_calls[i].function.name must be a
	// non-empty string），且带不带配对结果都会拒——带结果的脏条目原本会命中
	// keepCalls 原样出站，正是线上 503 的成因。删除动作完全复用两侧对称裁剪。
	keepCalls := map[string]bool{}
	for id := range callIDs {
		if nameBadIDs[id] {
			continue
		}
		if resultIDs[id] {
			keepCalls[id] = true
		}
	}
	changed := false
	// 1) assistant.tool_calls：按 keepCalls 对称裁剪——只留有结果的调用，过滤后为空则删键。
	//
	// 历史实现是「批内每个 id 都齐才整批保留，否则删掉整个 tool_calls 键」。那会留下
	// 无主结果：批 [c1,c2] 只回了 c1 时，调用侧整批被删，而 tool{c1} 仍按 id 命中
	// keepCalls 得以保留 —— 出站载荷于是变成「无 tool_calls 的 assistant + 孤儿 tool」，
	// 上游判 11148（tool calls and tool results do not match）并顶死整条会话。
	// 现在两侧共用同一份 keepCalls 按 id 对称裁剪（与 2) 的删除侧同口径），
	// 任何输入都不会再产生半截配对。
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			continue
		}
		tcs, ok := msg["tool_calls"].([]any)
		if !ok || len(tcs) == 0 {
			continue
		}
		keptCalls := make([]any, 0, len(tcs))
		for _, tci := range tcs {
			tc, ok := tci.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := tc["id"].(string); keepCalls[id] {
				keptCalls = append(keptCalls, tc)
			}
		}
		if len(keptCalls) == len(tcs) {
			continue // 整批齐全：零改动
		}
		changed = true
		if len(keptCalls) == 0 {
			delete(msg, "tool_calls")
			continue
		}
		msg["tool_calls"] = keptCalls
	}
	// 2) role:tool 结果：只有对应 tool_call 被保留才保留；孤儿结果整条删除；
	// 同一 call_id 的重复结果只留第一条（上游一个调用只认一条结果，多出来的判 11148）。
	kept := make([]any, 0, len(messages))
	seenResult := make(map[string]bool, len(resultIDs))
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			kept = append(kept, m)
			continue
		}
		if role, _ := msg["role"].(string); role == "tool" {
			id, _ := msg["tool_call_id"].(string)
			if !keepCalls[id] || seenResult[id] {
				changed = true
				continue
			}
			seenResult[id] = true
		}
		kept = append(kept, m)
	}
	if !changed {
		return messages, false
	}
	return kept, true
}

// mergeAdjacentToolCalls 把**背靠背**的 assistant 消息合成一条（tool_calls 依原序拼接）。
//
// 2026-09-20 实机定位并复现的 11148 事故根因：部分 OpenAI 兼容 agent 客户端回放历史时把
// 同一批并行工具调用拆成多条紧邻的独立 assistant 消息，出站载荷长成：
//
//	assistant tool_calls=[c00]
//	assistant tool_calls=[c01]
//	tool c00
//	tool c01
//
// 上游要求「声明 tool_calls 的 assistant 之后必须紧跟它自己的结果」——紧随的若是另一条带
// tool_calls 的 assistant，即返回 400 code=11148（extError tool_call_sequence_broken，
// "tool calls and tool results do not match, please start a new conversation and retry"），
// 整条会话报废：客户端每次重试重放同一条历史，池侧换号也无效（不是账号问题）。
//
// 对照实验（2026-09-20 在线上网关实测，同一批调用）：
//   - 拆成两条 assistant（Codex Desktop 报文形状）+ deepseek-v4.1-flash → 503 / 11148
//   - 合成一条 assistant（=本函数产物）      + deepseek-v4.1-flash → 200
//   - 拆成两条 assistant                     + glm-5.3-flash      → 200（该模型宽容）
//
// 即：**行为本身合法**（上述第一种形态在 OpenAI 规范里也说得通），是上游 deepseek 系模型的
// 校验更严。网关作为最后一道防线按最严口径归一，客户端不必感知。
//
// 合并条件按「前一条是否声明了 tool_calls」分两档：
//
//   - 前一条**带** tool_calls：紧随其后的 assistant 一律并进来（正文拼接、调用并批）。
//     合法的多轮里，声明了调用的 assistant 后面只能跟本批的 tool 结果，不可能紧跟另一条
//     assistant——所以这种形态在 wire 上必然是「前一批调用没有结果」的断轮，并批不会改变
//     合法会话的语义。后一条**带正文**也必须并：真实事故里 Responses 回放会把正文与后一批
//     调用落在同一条 assistant 上（「先说一句进度，再发两个 function_call」），前一批调用
//     被正文顶着 flush 成独立一条，出站即相邻两批，前一批成了无结果调用。
//   - 前一条**不带** tool_calls（纯正文）：只有后一条「无正文、只声明调用」时才合并（形态三，
//     Codex 同一轮先报进度再发 function_call）。双方都有正文时无法无损拼接，不猜语义——
//     那条路径在 wire 上不是断轮，只是两条真实回复相邻。
//
// 两条边界一致：只认**字符串或缺省**正文（数组正文可能含多模态块，拼接会丢结构，宁可漏修
// 也不改形状）；只有**相邻**才合并（隔着 user/tool/system 说明不是同一轮）。
//
// reasoning_content（thinking.go 的多轮回填字段）不丢：后一条有则搬到合并结果，两边都有则
// 换行拼接（deepseek 多轮要求 assistant 带思维链回填，丢弃会换一个错误）。
func mergeAdjacentToolCalls(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	out := make([]any, 0, len(messages))
	changed := false
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok || msg["role"] != "assistant" || len(out) == 0 {
			out = append(out, m)
			continue
		}
		prev, ok := out[len(out)-1].(map[string]any)
		if !ok || prev["role"] != "assistant" {
			out = append(out, m)
			continue
		}
		// 正文形状未知（多模态数组等）不拼接：宁可漏合并也不丢结构。
		// 例外是「后一条没有正文要贡献」（nil / 空串 / 空数组）——这一形态下前一条的
		// 正文原样保留、只并调用，不涉及任何拼接，前一条是数组也必须并。
		if !emptyContent(msg["content"]) && (!mergeableText(prev["content"]) || !mergeableText(msg["content"])) {
			out = append(out, m)
			continue
		}
		prevCalls, _ := prev["tool_calls"].([]any)
		curCalls, _ := msg["tool_calls"].([]any)
		if len(prevCalls) > 0 {
			// 前一条已声明调用：后一条的正文与调用都并进来（前一批调用无结果 = 断轮）。
			// 合并结果写进**新 map**，不改调用方传进来的消息（同一 body 被重复预处理时
			// 不会把同一批调用并两遍）。
			merged := cloneMessage(prev)
			joinAssistantText(merged, msg)
			if len(curCalls) > 0 {
				calls := make([]any, 0, len(prevCalls)+len(curCalls))
				calls = append(calls, prevCalls...)
				calls = append(calls, curCalls...)
				merged["tool_calls"] = calls
			}
			mergeReasoningContent(merged, msg)
			out[len(out)-1] = merged
			changed = true
			continue
		}
		// 形态三：前一条是纯正文，本条只声明调用（无正文）→ 把调用挂到前一条上，
		// 合成 assistant(正文 + tool_calls)。双方都有正文时不合并（不猜语义）。
		if len(curCalls) > 0 && emptyContent(msg["content"]) {
			if txt, _ := prev["content"].(string); txt != "" {
				merged := cloneMessage(prev)
				merged["tool_calls"] = curCalls
				mergeReasoningContent(merged, msg)
				out[len(out)-1] = merged
				changed = true
				continue
			}
		}
		out = append(out, m)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// cloneMessage 浅拷贝一条消息 map：合并写进副本，调用方传进来的报文保持不变。
// （深拷贝没必要——只改 content / tool_calls / reasoning_content 三个顶层键，
// 且都是整体替换而不是原地修改子结构。）
func cloneMessage(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mergeableText content 是否为「字符串、缺省或空数组」——可以无损耗拼接的正文。
// nil / 缺省 / 字符串都算可并，空数组等价于「没有正文」（部分客户端把 null 发成 []）；
// 非空多模态数组、数字等形状未知，一律判不可并（宁可漏修也不丢结构）。
func mergeableText(v any) bool {
	switch c := v.(type) {
	case nil, string:
		return true
	case []any:
		return len(c) == 0
	}
	return false
}

// joinAssistantText 把 cur 的正文合并进 prev：双方都空时保持原样（不写空串——空文本段
// 会撞 11151），只有一方有时直接取那一方，都有则按原顺序拼接。
func joinAssistantText(prev, cur map[string]any) {
	ps, _ := prev["content"].(string)
	cs, _ := cur["content"].(string)
	switch {
	case ps == "" && cs == "":
		return
	case ps == "":
		prev["content"] = cs
	case cs == "":
		prev["content"] = ps
	default:
		prev["content"] = ps + cs
	}
}

// mergeReasoningContent 把 src 的 reasoning_content 并入 dst（两边都有则换行拼接）。
// deepseek 多轮要求 assistant 带思维链回填，合并时丢弃会换一个错误。
func mergeReasoningContent(dst, src map[string]any) {
	rc, _ := src["reasoning_content"].(string)
	if rc == "" {
		return
	}
	if prevRC, _ := dst["reasoning_content"].(string); prevRC != "" {
		dst["reasoning_content"] = prevRC + "\n" + rc
		return
	}
	dst["reasoning_content"] = rc
}

// emptyContent content 是否为空（缺失 / nil / 空串 / 空数组）。
// 空数组也必须算空：有客户端把"没有正文"发成 `content: []` 而不是 null，此前按
// "非字符串一律非空"处理 → 背靠背的两条 assistant(tool_calls) 不合并 → 上游
// deepseek 系判 11148（正是 mergeAdjacentToolCalls 要挡的形态，条件漏了 []）。
// 非空数组仍视为有内容：宁可漏合并，也不丢内容。
func emptyContent(v any) bool {
	switch c := v.(type) {
	case nil:
		return true
	case string:
		return c == ""
	case []any:
		return len(c) == 0
	}
	return false
}

// toolCallNameEmpty 判断 assistant.tool_calls[] 单项的 function.name 是否为空。
// 仅当 function 对象存在、name 字段存在且为空白字符串时判真；
// function / name 字段缺失时判假——历史报文里存在不带 function 的占位条目，
// 上游不会因此拒参，这里不扩大打击面。
func toolCallNameEmpty(tc map[string]any) bool {
	fn, ok := tc["function"].(map[string]any)
	if !ok {
		return false
	}
	name, ok := fn["name"].(string)
	if !ok {
		return false
	}
	return strings.TrimSpace(name) == ""
}
