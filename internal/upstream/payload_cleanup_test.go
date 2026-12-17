package upstream

import (
	"encoding/json"
	"testing"
)

// 客户端侧提示字段（store / prompt_cache_retention）不发给上游；其余字段原样保留。
func TestPrepareBodyDropsClientHintFields(t *testing.T) {
	src := `{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}],"store":true,"prompt_cache_retention":"24h","temperature":0.3}`
	out := PrepareBodyOpt([]byte(src), false)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal: %v body=%s", err, out)
	}
	if _, ok := obj["store"]; ok {
		t.Errorf("store 仍留在出站 body: %s", out)
	}
	if _, ok := obj["prompt_cache_retention"]; ok {
		t.Errorf("prompt_cache_retention 仍留在出站 body: %s", out)
	}
	if obj["temperature"] != 0.3 {
		t.Errorf("temperature 被改动: %v", obj["temperature"])
	}
	if obj["stream"] != true {
		t.Errorf("stream 应为 true: %v", obj["stream"])
	}
}
