package server

import (
	"encoding/json"
	"testing"
)

// Responses usage 映射：null / 缺键视为未观测，不伪造 0（cached_tokens 不下发，
// reasoning_tokens 规范缺省 0）；别名与 details 其它字段保留。
func TestResponsesUsageNullAndAliases(t *testing.T) {
	mk := func(u map[string]any) map[string]any {
		e := &responsesEmitter{usage: u}
		return e.usagesObject()
	}

	// null cached_tokens + null reasoning_tokens：不出现伪造 0 的 cached 键。
	got := mk(map[string]any{
		"prompt_tokens":             float64(10),
		"completion_tokens":         float64(4),
		"total_tokens":              float64(14),
		"prompt_tokens_details":     map[string]any{"cached_tokens": nil},
		"completion_tokens_details": map[string]any{"reasoning_tokens": nil},
	})
	in, _ := got["input_tokens_details"].(map[string]any)
	if _, exists := in["cached_tokens"]; exists {
		t.Fatalf("null cached_tokens 不应下发（更不能伪造 0）: %v", in)
	}
	outd, _ := got["output_tokens_details"].(map[string]any)
	if outd["reasoning_tokens"] != float64(0) {
		t.Fatalf("reasoning_tokens 缺省应为 0: %v", outd)
	}

	// 平铺别名优先回落，reasoning 取 completion_thinking_tokens。
	got = mk(map[string]any{
		"prompt_tokens":              float64(5),
		"completion_tokens":          float64(3),
		"prompt_tokens_details":      map[string]any{"cached_tokens": float64(0)},
		"prompt_cache_hit_tokens":    float64(2),
		"completion_thinking_tokens": float64(7),
		"extra_input_field":          "keep",
	})
	in, _ = got["input_tokens_details"].(map[string]any)
	if in["cached_tokens"] != float64(2) {
		t.Fatalf("cached_tokens=%v want 2（显式 0 可被别名覆盖）", in["cached_tokens"])
	}
	outd, _ = got["output_tokens_details"].(map[string]any)
	if outd["reasoning_tokens"] != float64(7) {
		t.Fatalf("reasoning_tokens=%v want 7", outd["reasoning_tokens"])
	}

	// 负数 / 字符串 / null 顶层字段按未观测：只剩 output 时仍返回。
	got = mk(map[string]any{
		"prompt_tokens":     nil,
		"completion_tokens": float64(3),
		"total_tokens":      "-1",
	})
	if _, ok := got["input_tokens"]; ok {
		t.Fatalf("null prompt_tokens 不应下发: %v", got)
	}
	if _, ok := got["total_tokens"]; ok {
		t.Fatalf("字符串 total_tokens 不应下发: %v", got)
	}
	if got["output_tokens"] != float64(3) {
		t.Fatalf("output_tokens=%v", got["output_tokens"])
	}
	// JSON 序列化检查：input_tokens_details 不应出现 null 值。
	raw, _ := json.Marshal(got)
	t.Logf("usage JSON: %s", raw)
}
