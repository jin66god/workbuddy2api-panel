package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestSessionDeadGateThresholdAndClear(t *testing.T) {
	g := &sessionDeadGate{}
	if active, _ := g.note("cn", "u1", false); active {
		t.Fatal("单号 12153 不应触发熔断")
	}
	if _, paused := g.paused("cn"); paused {
		t.Fatal("单号 12153 后不应处于熔断态")
	}
	if active, _ := g.note("cn", "u2", false); !active {
		t.Fatal("同域 60s 内第二个不同号 12153 应触发熔断")
	}
	until, paused := g.paused("cn")
	if !paused || until.IsZero() {
		t.Fatal("熔断期内 paused() 应为 true")
	}
	// 熔断期内新命中不续期。
	if active, u2 := g.note("cn", "u3", false); !active || !u2.Equal(until) {
		t.Fatalf("熔断期内命中不应续期: active=%v until=%s want=%s", active, u2, until)
	}
	if g.clear("cn", "u9") != true {
		t.Fatal("成功请求应提前解除熔断")
	}
	if _, paused := g.paused("cn"); paused {
		t.Fatal("clear 后不应仍处于熔断态")
	}
}

func TestSessionDeadGateAlreadyDisabledIgnored(t *testing.T) {
	g := &sessionDeadGate{}
	if active, _ := g.note("cn", "u1", true); active {
		t.Fatal("已禁用号复测再回 12153 不应计数")
	}
	if active, _ := g.note("cn", "u2", true); active {
		t.Fatal("两个已禁用号也不应触发熔断")
	}
	if _, paused := g.paused("cn"); paused {
		t.Fatal("已禁用号不应触发熔断")
	}
}

func TestSessionDeadGateSameUIDNotCountedTwice(t *testing.T) {
	g := &sessionDeadGate{}
	for i := 0; i < 5; i++ {
		if active, _ := g.note("cn", "same", false); active {
			t.Fatal("同一账号重复命中不应触发熔断")
		}
	}
	if _, paused := g.paused("cn"); paused {
		t.Fatal("同一账号不应触发熔断")
	}
}

func TestSessionDeadGateRealmIsolationAndWindowExpiry(t *testing.T) {
	oldWin := sessionDeadBurstWindow
	sessionDeadBurstWindow = 20 * time.Millisecond
	defer func() { sessionDeadBurstWindow = oldWin }()

	g := &sessionDeadGate{}
	g.note("cn", "c1", false)
	g.note("global", "g1", false)
	if active, _ := g.note("global", "g2", false); !active {
		t.Fatal("global 域两个不同号应触发熔断")
	}
	if _, paused := g.paused("cn"); paused {
		t.Fatal("global 熔断不应影响 cn 域")
	}
	// cn 域的第一次命中已过窗，第二次不触发。
	time.Sleep(30 * time.Millisecond)
	if active, _ := g.note("cn", "c2", false); active {
		t.Fatal("窗外旧命中不应参与计数")
	}
}

// TestSessionDeadCircuitStopsDispatchWithNoUpstreamCalls 熔断期内新请求应零上游调用、
// 直接 503 session_dead_circuit_open（同域仍有健康号也不派发）。
func TestSessionDeadCircuitStopsDispatchWithNoUpstreamCalls(t *testing.T) {
	var calls int
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, sseOK, true
	})
	a1 := &auth.Auth{UID: "sd1", AccessToken: "at1", ExpiresAt: 9999999999}
	a2 := &auth.Auth{UID: "sd2", AccessToken: "at2", ExpiresAt: 9999999999}
	a3 := &auth.Auth{UID: "sd3", AccessToken: "at3", ExpiresAt: 9999999999}
	p := testPoolWith(a1, a2, a3)
	h := NewHandler(Config{Pool: p, Upstream: up})

	// 两个不同号先后 12153（先禁用，再记账）。
	h.applyErrorPolicyFor(a1, a1.UID, upstream.ErrSessionDead, "12153 refresh token revoked", "glm-5.2", nil)
	if _, paused := h.sessionDead.paused("cn"); paused {
		t.Fatal("第一个号 12153 后不应熔断")
	}
	h.applyErrorPolicyFor(a2, a2.UID, upstream.ErrSessionDead, "12153 refresh token revoked", "glm-5.2", nil)
	until, paused := h.sessionDead.paused("cn")
	if !paused {
		t.Fatal("第二个不同号 12153 后应熔断")
	}

	body := []byte(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body)))
	if calls != 0 {
		t.Fatalf("熔断期内不应发上游请求，calls=%d", calls)
	}
	if rec.Code != 503 {
		t.Fatalf("status=%d want 503 body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body 不是 JSON: %v %s", err, rec.Body.String())
	}
	errObj, _ := resp["error"].(map[string]any)
	if errObj == nil || errObj["code"] != sessionDeadCircuitCode {
		t.Fatalf("code=%v want %s body=%s", errObj["code"], sessionDeadCircuitCode, rec.Body.String())
	}
	if ra := rec.Header().Get("Retry-After"); ra == "" {
		t.Fatal("熔断响应应带 Retry-After")
	}
	if _, ok := resp["gateway_hint"]; !ok && !strings.Contains(rec.Body.String(), "12153") {
		t.Fatalf("响应应说明 12153 熔断: %s", rec.Body.String())
	}
	if time.Until(until) <= 0 {
		t.Fatalf("熔断截止时刻应在未来: %s", until)
	}
}
