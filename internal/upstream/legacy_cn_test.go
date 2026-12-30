package upstream

import (
	"net/http"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestLegacyCN538Shape 国内 5.3.8 老客户端形态（beta 对照开关）：
// 版本号/UA/x-stainless 取 5.3.8 形态，且不发 5.13.x 才有的头与 X-Device-Token；
// 国际版账号不受影响。
func TestLegacyCN538Shape(t *testing.T) {
	SetLegacyCN(true)
	defer SetLegacyCN(false)

	got := http.Header{}
	c := captureClient(&got)
	a := &auth.Auth{UID: "u1", Domain: "www.workbuddy.cn", AccessToken: "at"}

	if v := c.clientVersionFor(a); v != "5.3.8" {
		t.Fatalf("CN clientVersionFor=%q want 5.3.8", v)
	}
	req, err := http.NewRequest(http.MethodPost, c.chatBase(a)+"/v2/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.ChatHeaders(req, a, "", ChatMeta{})
	if ua := req.Header.Get("User-Agent"); ua != "WorkBuddy/5.3.8" {
		t.Errorf("CN UA=%q want WorkBuddy/5.3.8", ua)
	}
	if v := req.Header.Get("x-stainless-package-version"); v != "6.25.0" {
		t.Errorf("x-stainless-package-version=%q want 6.25.0", v)
	}
	for _, h := range []string{
		"X-Device-Token", "X-Client-Version", "X-Client-Platform", "X-Client-Product",
		"X-Agent-Core", "X-Feature-Module", "X-Agent-Runtime", "X-Agent-Type",
	} {
		if v := req.Header.Get(h); v != "" {
			t.Errorf("legacy CN 不应发送 %s，实际=%q", h, v)
		}
	}
	if v := req.Header.Get("X-IDE-Version"); v != "5.3.8" {
		t.Errorf("X-IDE-Version=%q want 5.3.8", v)
	}

	// 国际版不受开关影响。
	g := &auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "at"}
	if v := c.clientVersionFor(g); v != "5.13.4" {
		t.Errorf("global clientVersionFor=%q want 5.13.4", v)
	}
}
