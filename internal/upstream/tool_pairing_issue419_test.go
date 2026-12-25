package upstream

import "testing"

// 首条 tool 结果之前的 system/developer 插入消息必须后移到结果之后，
// 否则出站 assistant → system → tool 会被上游判 11148。
func TestToolPairingInsertedBeforeFirstResult(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "q"},
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{hubCall("c0", "bash")}},
		map[string]any{"role": "developer", "content": "hook notice"},
		hubTool("c0", "ok"),
		map[string]any{"role": "user", "content": "next"},
	}
	got := hubWire(t, msgs)
	// 找 assistant 位置，其后紧跟的必须是 tool。
	ai := -1
	for i, m := range got {
		if m["role"] == "assistant" {
			ai = i
			break
		}
	}
	if ai < 0 || ai+1 >= len(got) || got[ai+1]["role"] != "tool" {
		t.Fatalf("assistant 后必须紧跟 tool，got=%v", got)
	}
	if ai+2 >= len(got) || got[ai+2]["role"] != "system" {
		t.Fatalf("插入的 system 应后移到 tool 之后，got=%v", got)
	}
	assertWirePaired(t, got)
}

// 本批没有结果时（结果被客户端丢了），遇到 user 轮次边界就停，不动原顺序。
func TestToolPairingNoResultStopsAtUser(t *testing.T) {
	msgs := []any{
		map[string]any{"role": "user", "content": "q"},
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{hubCall("c0", "bash")}},
		map[string]any{"role": "user", "content": "next"},
	}
	got := hubWire(t, msgs)
	if len(got) != 3 {
		t.Fatalf("无结果调用应只摘掉 tool_calls、不搬 user，got=%v", got)
	}
	if tc, _ := got[1]["tool_calls"].([]any); len(tc) != 0 {
		t.Fatalf("无结果 tool_calls 应被清理，got=%v", got)
	}
}
