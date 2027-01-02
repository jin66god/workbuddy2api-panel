package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestParseFreeQuotaLimitSignal(t *testing.T) {
	resetUnix := int64(1767312000)
	body := `{"code":6004,"msg":"limit","displayType":"LIMIT_AUTHORIZE","resetAt":` +
		`1767312000,"quota":{"model":"deepseek-v4.1-flash","status":"pending_auth","percent":100,"reset_at":` +
		`1767312000}}`
	sig := ParseFreeQuotaLimitSignal(body)
	if !sig.CanAuthorize || sig.ExplicitDenied {
		t.Fatalf("sig=%+v want CanAuthorize", sig)
	}
	if sig.ResetAt.Unix() != resetUnix {
		t.Fatalf("ResetAt=%v want unix %d", sig.ResetAt, resetUnix)
	}
	if sig.Quota == nil || sig.Quota.Model != "deepseek-v4.1-flash" || sig.Quota.Status != FreeQuotaStatusPendingAuth {
		t.Fatalf("Quota=%+v", sig.Quota)
	}

	// exhausted → 明确不可授权
	ex := `{"code":6023,"quota":{"model":"m","status":"exhausted","percent":100},"actions":["authorizeContinue"]}`
	if sig := ParseFreeQuotaLimitSignal(ex); !sig.ExplicitDenied || sig.CanAuthorize {
		t.Fatalf("exhausted sig=%+v want ExplicitDenied", sig)
	}

	// actions 不含 authorizeContinue → 明确不可授权
	noAct := `{"code":6004,"displayType":"LIMIT_AUTHORIZE","actions":["other"]}`
	if sig := ParseFreeQuotaLimitSignal(noAct); !sig.ExplicitDenied || sig.CanAuthorize {
		t.Fatalf("no authorize action sig=%+v want ExplicitDenied", sig)
	}

	// 非 JSON 零值
	if sig := ParseFreeQuotaLimitSignal("plain text"); sig.CanAuthorize || sig.ExplicitDenied || !sig.ResetAt.IsZero() {
		t.Fatalf("non-json sig=%+v want zero", sig)
	}
}

func TestParseRateResetStructured(t *testing.T) {
	// 秒
	body := `{"code":6023,"msg":"limit","reset_at":1767312000}`
	ts, ok := ParseRateReset(body)
	if !ok || ts.Unix() != 1767312000 {
		t.Fatalf("seconds: ts=%v ok=%v", ts, ok)
	}
	// 毫秒
	body = `{"code":6004,"error":{"data":{"quota":{"model":"m","status":"pending_auth","percent":100,"reset_at":1767312000000}}}}`
	ts, ok = ParseRateReset(body)
	if !ok || ts.Unix() != 1767312000 {
		t.Fatalf("millis: ts=%v ok=%v", ts, ok)
	}
	// 文案优先于结构化
	body = `{"code":6004,"msg":"将在 2026-09-11 18:33:27 UTC+8 重置","reset_at":1767312000}`
	ts, ok = ParseRateReset(body)
	if !ok || ts.Format("2006-01-02 15:04:05") != "2026-09-11 18:33:27" {
		t.Fatalf("text priority: ts=%v ok=%v", ts, ok)
	}
}

func TestIsFreeQuotaRateLimit(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"code":6004,"msg":"x"}`, true},
		{`{"code": 6023,"msg":"x"}`, true},
		{`{"code":"6003"}`, true},
		{`429 model rate limit: {"code":6008,"msg":"x"}`, true},
		{`{"code":6001,"msg":"per-second"}`, false},
		{`{"code":6002,"msg":"per-minute"}`, false},
		{`{"code":14024,"msg":"model pool"}`, false},
		{`{"code":11102,"msg":"service info not found"}`, false},
		{`plain`, false},
	}
	for _, c := range cases {
		if got := IsFreeQuotaRateLimit(c.body); got != c.want {
			t.Errorf("IsFreeQuotaRateLimit(%q)=%v want %v", c.body, got, c.want)
		}
	}
	if !IsModelRateLimit(`{"code":6023,"msg":"limit"}`) {
		t.Error("IsModelRateLimit must accept 6023")
	}
}

func TestFreeQuotaProgressAndAuthorize(t *testing.T) {
	var progressCalls, authCalls int32
	var gotPath, gotBody, gotAuth, gotUA, gotEnc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotPath, gotBody, gotAuth = r.URL.Path, string(raw), r.Header.Get("Authorization")
		gotUA, gotEnc = r.Header.Get("User-Agent"), r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case freeQuotaProgressPath:
			atomic.AddInt32(&progressCalls, 1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[{"model":"deepseek-v4.1-flash","status":"pending_auth","percent":100,"reset_at":1767312000}]}}`))
		case freeQuotaAuthorizePath:
			atomic.AddInt32(&authCalls, 1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"quota":{"model":"deepseek-v4.1-flash","status":"authorized","percent":100,"reset_at":1767312000}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New()
	c.ChatBaseCN = srv.URL
	c.HTTP = srv.Client()
	a := &auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: time.Now().Add(time.Hour).Unix()}

	snaps, err := c.FreeQuotaProgress(context.Background(), a, []string{"deepseek-v4.1-flash"})
	if err != nil {
		t.Fatalf("progress err=%v", err)
	}
	if len(snaps) != 1 || snaps[0].Status != FreeQuotaStatusPendingAuth || snaps[0].ResetAt.Unix() != 1767312000 {
		t.Fatalf("snaps=%+v", snaps)
	}
	if gotPath != freeQuotaProgressPath || gotAuth != "Bearer at1" || gotUA != "node" || gotEnc != acceptEncodingNodeFetch {
		t.Fatalf("progress request path=%s auth=%s ua=%s enc=%s", gotPath, gotAuth, gotUA, gotEnc)
	}
	var payload map[string][]string
	if err := json.Unmarshal([]byte(gotBody), &payload); err != nil || len(payload["models"]) != 1 || payload["models"][0] != "deepseek-v4.1-flash" {
		t.Fatalf("progress body=%s", gotBody)
	}

	snap, err := c.AuthorizeFreeQuotaCredit(context.Background(), a, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatalf("authorize err=%v", err)
	}
	if snap.Status != FreeQuotaStatusAuthorized || !snap.Granted() {
		t.Fatalf("snap=%+v", snap)
	}
	if gotPath != freeQuotaAuthorizePath || !strings.Contains(gotBody, `"model":"deepseek-v4.1-flash"`) {
		t.Fatalf("authorize request path=%s body=%s", gotPath, gotBody)
	}
	if atomic.LoadInt32(&progressCalls) != 1 || atomic.LoadInt32(&authCalls) != 1 {
		t.Fatalf("calls progress=%d authorize=%d", progressCalls, authCalls)
	}

	// 国际版必须拒绝（CN-only）
	ga := &auth.Auth{UID: "g1", AccessToken: "atg", Domain: "www.workbuddy.ai"}
	if _, err := c.FreeQuotaProgress(context.Background(), ga, []string{"m"}); err == nil {
		t.Fatal("global account must be rejected")
	}
}
