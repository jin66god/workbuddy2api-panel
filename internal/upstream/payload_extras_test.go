package upstream

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInjectClientExtras(t *testing.T) {
	obj := map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
		"reasoning_effort": "high",
	}
	injectClientExtras(obj, "2.185.0", "conv-1", "req-1", false)
	if obj["cache_retention"] != "long" {
		t.Fatalf("cache_retention=%v", obj["cache_retention"])
	}
	if obj["reasoning_summary"] != "auto" {
		t.Fatalf("reasoning_summary=%v", obj["reasoning_summary"])
	}
	ev, _ := obj["extra_vars"].(map[string]any)
	if ev == nil || ev["initiator"] != "user" || ev["interactionType"] != "prompt" {
		t.Fatalf("extra_vars=%v", ev)
	}
	hm, _ := ev["harnessMetadata"].(string)
	var meta map[string]any
	if err := json.Unmarshal([]byte(hm), &meta); err != nil {
		t.Fatalf("harnessMetadata 不是 JSON 对象串: %v", hm)
	}
	if meta["harnessVersion"] != "2.185.0" || meta["stepIndex"].(float64) != 0 {
		t.Fatalf("meta=%v", meta)
	}
	cid, _ := meta["contextWindowId"].(string)
	if len(cid) != 36 || strings.Count(cid, "-") != 4 {
		t.Fatalf("contextWindowId 形态=%q", cid)
	}
	// 同一会话稳定、已有键不覆盖
	obj2 := map[string]any{"model": "m", "cache_retention": "short", "extra_vars": map[string]any{"x": 1}}
	injectClientExtras(obj2, "2.185.0", "conv-1", "req-1", false)
	if obj2["cache_retention"] != "short" {
		t.Fatal("已带 cache_retention 不应被覆盖")
	}
	if _, ok := obj2["reasoning_summary"]; ok {
		t.Fatal("未请求推理时不应补 reasoning_summary")
	}
}
