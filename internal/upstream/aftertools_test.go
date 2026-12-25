package upstream

import (
	"encoding/json"
	"testing"
)

func TestIsAfterToolsRefused(t *testing.T) {
	for _, s := range []string{
		`{"code":11153,"msg":"messages must end with a user message"}`,
		`{"code":"11153"}`,
	} {
		if !IsAfterToolsRefused(s) {
			t.Fatalf("want true: %s", s)
		}
	}
	if IsAfterToolsRefused(`{"code":111530}`) {
		t.Fatal("111530 不应命中")
	}
}

func TestReplyAfterTools(t *testing.T) {
	body := []byte(`{"model":"m","messages":[
{"role":"user","content":"q"},
{"role":"assistant","content":"","tool_calls":[{"id":"c0","type":"function","function":{"name":"x","arguments":"{}"}}]},
{"role":"tool","tool_call_id":"c0","content":"r"},
{"role":"user","content":"continue"}]}`)
	out, ok := ReplyAfterTools(body)
	if !ok {
		t.Fatal("应插入空 assistant")
	}
	_, _ = out, ok
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("marshal: %v", err)
	}
	msgs := obj["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("want 5 msgs, got %d", len(msgs))
	}
	if msgs[3].(map[string]any)["role"] != "assistant" {
		t.Fatalf("第 4 条应为空 assistant: %v", msgs[3])
	}
	// 结尾不是 user → 不改
	if _, ok := ReplyAfterTools([]byte(`{"messages":[{"role":"tool","tool_call_id":"c0","content":"r"}]}`)); ok {
		t.Fatal("结尾非 user 不应改")
	}
}
