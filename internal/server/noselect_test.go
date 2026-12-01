package server

import (
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func resetNoSelectLog() {
	noSelectMu.Lock()
	noSelectLast = map[string]time.Time{}
	noSelectMu.Unlock()
}

// TestLogNoSelectableUsesFinalCode no_pick 日志必须带最终响应码，而不是写死 503：
// 全池该模型繁忙时实际回 400，被封号潮暂停时回 upstream_restriction_wave。
func TestLogNoSelectableUsesFinalCode(t *testing.T) {
	h := NewHandler(Config{Pool: pool.New("")})
	resetNoSelectLog()

	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	h.logNoSelectable("cn", "glm-5.2", 400, "model_busy", pool.NoPick{Total: 3, Healthy: 3, Cooling: 3})
	line := buf.String()

	if !strings.Contains(line, "400 model_busy") {
		t.Errorf("日志应带最终状态码 400 model_busy: %s", line)
	}
	if strings.Contains(line, "503") {
		t.Errorf("日志写死了 503，与响应不符: %s", line)
	}
	if strings.Contains(line, "healthy>0 说明") {
		t.Errorf("healthy==0 时仍带「healthy>0 说明…」的错误断言: %s", line)
	}
	if !strings.Contains(line, "no_pick{") {
		t.Errorf("日志缺少成因拆解: %s", line)
	}
}

// TestNoPickLogFiresAtFinalCode 端到端：唯一账号被禁用 → 503 no_healthy_account，
// no_pick 日志必须在最终错误码定稿后出现，且带真实 503 与 code。
func TestNoPickLogFiresAtFinalCode(t *testing.T) {
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	p.Disable("u1", "test")
	h := NewHandler(Config{Pool: p, Upstream: newFakeUpstream(t, func(string) (int, string, bool) {
		return 200, sseOK, true
	})})
	resetNoSelectLog()

	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[]}`)))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s want 503", rec.Code, rec.Body)
	}
	line := buf.String()
	if !strings.Contains(line, "no_pick{") {
		t.Fatalf("全池选不到号时必须有 no_pick 日志: %s", line)
	}
	if !strings.Contains(line, "503 no_healthy_account") {
		t.Errorf("日志状态码与响应不一致: %s", line)
	}
}
