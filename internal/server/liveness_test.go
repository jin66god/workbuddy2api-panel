package server

import (
	"context"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// TestTestAccountRecoversAfterLiveness 测活走真实 chatCompletions 路径：钉死指定账号
// （即使它在冷却），成功后记入 LastLiveness 并解除冷却。
func TestTestAccountRecoversAfterLiveness(t *testing.T) {
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		return 200, orphanOnlySSE("你好，我在。"), true
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	p.Cooldown("u1", pool.CoolSoft, 600_000_000_000, "429")
	h := NewHandler(Config{Pool: p, Upstream: up})

	res, reply, err := h.TestAccount(context.Background(), "u1", "glm-5.2", false)
	if err != nil {
		t.Fatalf("TestAccount: %v", err)
	}
	if !res.OK || res.Model != "glm-5.2" {
		t.Fatalf("测活结果异常: %+v reply=%q", res, reply)
	}
	if st, _ := p.Status("u1"); st.Cooling {
		t.Fatalf("测通后应解除冷却: %+v", st)
	}
	if st, _ := p.Status("u1"); st.LastLiveness == nil || !st.LastLiveness.OK {
		t.Fatalf("应记入 LastLiveness: %+v", st.LastLiveness)
	}
}

func TestTestAccountUnknownUID(t *testing.T) {
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, "", false })
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	if _, _, err := h.TestAccount(context.Background(), "nope", "glm-5.2", false); err == nil {
		t.Fatal("未知账号应返回 error")
	}
}
