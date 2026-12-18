package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestGlobalAccountCheckinUsesDailyCheckin 国际版签到活动已开放：面板单号签到
// 不得再按 realm 提前拒绝，必须真实命中 /daily-checkin 并返回 checked。
func TestGlobalAccountCheckinUsesDailyCheckin(t *testing.T) {
	old := auth.GlobalEnabled()
	auth.SetGlobalEnabled(true)
	t.Cleanup(func() { auth.SetGlobalEnabled(old) })

	var requests atomic.Int32
	var checkinHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "/daily-checkin") {
			checkinHits.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"msg":"OK","data":{"credit":25,"daily_credit":25,"streak_days":3}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"message":"OK","data":{}}`))
	}))
	defer srv.Close()

	a := &auth.Auth{UID: "global-1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}
	if _, err := auth.BackfillRealmFor(a, "global"); err != nil {
		t.Fatalf("BackfillRealmFor(global): %v", err)
	}
	p := pool.New("")
	p.Add(a)
	up := &upstream.Client{
		HTTP:              srv.Client(),
		GlobalEnabled:     true,
		ChatBaseCN:        srv.URL,
		BillingBaseCN:     srv.URL,
		ChatBaseGlobal:    srv.URL,
		BillingBaseGlobal: srv.URL,
	}
	pn := New(Config{Version: "test", Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/accounts/global-1/checkin", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Done  bool   `json:"checkin_done"`
		State string `json:"checkin_state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Done || response.State != "checked" {
		t.Fatalf("response=%+v body=%s", response, rec.Body.String())
	}
	if checkinHits.Load() == 0 || requests.Load() == 0 {
		t.Fatalf("global check-in did not reach daily-checkin (checkinHits=%d requests=%d)", checkinHits.Load(), requests.Load())
	}
}
