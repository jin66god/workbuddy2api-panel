package upstream

import "testing"

// messages[].content 为 null/缺失/空数组时归一为 ""，非空结构不动。
func TestNormalizeMessageContentNull(t *testing.T) {
	obj := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": nil},
			map[string]any{"role": "assistant", "tool_calls": []any{}},
			map[string]any{"role": "user", "content": []any{}},
			map[string]any{"role": "user", "content": "ok"},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "x"}}},
		},
	}
	normalizeMessageContent(obj)
	msgs := obj["messages"].([]any)
	for _, i := range []int{0, 1, 2} {
		if got, ok := msgs[i].(map[string]any)["content"].(string); !ok || got != "" {
			t.Fatalf("msg[%d] content=%v want \"\"", i, msgs[i].(map[string]any)["content"])
		}
	}
	if got := msgs[3].(map[string]any)["content"]; got != "ok" {
		t.Fatalf("字符串被改: %v", got)
	}
	if parts, ok := msgs[4].(map[string]any)["content"].([]any); !ok || len(parts) != 1 {
		t.Fatalf("非空数组被改: %v", msgs[4].(map[string]any)["content"])
	}
}
