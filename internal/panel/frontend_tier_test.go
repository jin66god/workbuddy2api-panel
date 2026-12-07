package panel

import (
	"os"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestPanelModelEntryExposesTier 档位徽章（订阅优先）必须透到面板模型列表：
// 客户端能看到的标签，面板也要能看到，否则同一台机器两个口径。
func TestPanelModelEntryExposesTier(t *testing.T) {
	mi := upstream.ModelInfo{ID: "glm-5.3", Name: "GLM-5.3", TierID: "standard", TierLabel: "订阅优先", TierNote: "资源紧张，订阅会员享受优先调度。"}
	e := panelModelEntry("cn", mi, nil, "", nil)
	if e["tier_label"] != "订阅优先" || e["subscription_priority"] != true || e["tier_hint"] == "" {
		t.Fatalf("tier 字段未透出: %v", e)
	}
	// 无档位的模型不应凭空多出字段。
	plain := panelModelEntry("cn", upstream.ModelInfo{ID: "deepseek-v4.1-flash"}, nil, "", nil)
	if _, ok := plain["tier_label"]; ok {
		t.Error("无档位模型不应带 tier_label")
	}
}

// TestAppJSRendersTierBadge 前端倍率列必须渲染 tier_label（静态断言，不跑浏览器）。
func TestAppJSRendersTierBadge(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, "m.tier_label") || !strings.Contains(s, "m.tier_hint") {
		t.Fatal("app.js 的 rateCell 未渲染 tier_label / tier_hint")
	}
}
