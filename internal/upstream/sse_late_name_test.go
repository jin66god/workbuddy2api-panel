package upstream

import "testing"

// 首片只有 id/arguments 而无 name 时，后到的 name 不能被当重复分片删掉。
func TestStripToolCallNamesLateName(t *testing.T) {
	seen := map[int]bool{}
	frame := func(name string, hasName bool) map[string]any {
		fn := map[string]any{"arguments": "{"}
		if hasName {
			fn["name"] = name
		}
		return map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{
				"tool_calls": []any{map[string]any{"index": float64(0), "function": fn}},
			}}},
		}
	}
	// 首片无 name
	f1 := frame("", false)
	stripToolCallNames(f1, seen)
	if seen[0] {
		t.Fatal("首片无 name 不应记 seen")
	}
	// 后到的 name 必须透传
	f2 := frame("bash", true)
	stripToolCallNames(f2, seen)
	tc := f2["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if got := tc["function"].(map[string]any)["name"]; got != "bash" {
		t.Fatalf("后到的 name 被删: %v", got)
	}
	if !seen[0] {
		t.Fatal("透传非空 name 后应记 seen")
	}
	// 再后续重复 name 仍应删除
	f3 := frame("bash", true)
	stripToolCallNames(f3, seen)
	tc3 := f3["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if _, ok := tc3["function"].(map[string]any)["name"]; ok {
		t.Fatal("已透传 name 后的重复分片应删除 name 键")
	}
}
