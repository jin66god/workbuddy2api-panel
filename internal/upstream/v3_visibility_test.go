package upstream

import "testing"

// TestApplyModelVisibility 客户端可选集合（agents 并集）之外的全量条目只标 Hidden。
func TestApplyModelVisibility(t *testing.T) {
	out := map[string]ModelInfo{
		"glm-5.2":        {ID: "glm-5.2"},
		"deepseek-v3-1":  {ID: "deepseek-v3-1"},
		"hy4dev1128-exp": {ID: "hy4dev1128-exp"},
	}
	applyModelVisibility(out, []string{"glm-5.2", " glm-5.2 ", ""})
	if out["glm-5.2"].Hidden {
		t.Error("可见模型不该被标 Hidden")
	}
	if !out["deepseek-v3-1"].Hidden || !out["hy4dev1128-exp"].Hidden {
		t.Error("集合外条目应标 Hidden")
	}
	// 集合为空（上游没下发 agents）时一个都不标，避免整张目录被清空。
	out2 := map[string]ModelInfo{"a": {ID: "a"}}
	applyModelVisibility(out2, nil)
	if out2["a"].Hidden {
		t.Error("无 agents 时不应标记任何条目")
	}
}

// TestApplyModelTiers 档位徽章只挂启用中的、且不覆盖已挂的档位。
func TestApplyModelTiers(t *testing.T) {
	out := map[string]ModelInfo{
		"glm-5.3":   {ID: "glm-5.3"},
		"kimi-k3.1": {ID: "kimi-k3.1"},
	}
	badge := &struct {
		Label string `json:"label"`
	}{Label: "订阅优先"}
	hover := &struct {
		TextZh string `json:"textZh"`
	}{TextZh: "资源紧张，订阅会员享受优先调度。"}
	applyModelTiers(out, []v3ModelTier{
		{Tier: "standard", Enabled: true, ModelIDs: []string{"glm-5.3", "kimi-k3.1", "not-exist"}, Badge: badge, Hover: hover},
		{Tier: "off", Enabled: false, ModelIDs: []string{"glm-5.3"}, Badge: badge},
		{Tier: "other", Enabled: true, ModelIDs: []string{"glm-5.3"}, Badge: badge},
	})
	if out["glm-5.3"].TierLabel != "订阅优先" || out["glm-5.3"].TierID != "standard" {
		t.Fatalf("glm-5.3 档位=%q/%q", out["glm-5.3"].TierLabel, out["glm-5.3"].TierID)
	}
	if out["glm-5.3"].TierNote == "" {
		t.Error("档位说明未挂上")
	}
	if out["kimi-k3.1"].TierLabel != "订阅优先" {
		t.Error("kimi-k3.1 档位未挂上")
	}
	// 未启用的档位不生效、已挂的不被后续档位覆盖
	if out["glm-5.3"].TierID == "off" || out["glm-5.3"].TierID == "other" {
		t.Error("已挂档位被覆盖或未启用档位生效")
	}
}
