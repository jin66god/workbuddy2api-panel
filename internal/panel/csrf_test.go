package panel

import (
	"net/http/httptest"
	"testing"
)

// 跨站写请求必须 403；同源、无证据（curl/脚本）放行；反代改写 Host 时
// Sec-Fetch-Site: same-origin 仍放行。
func TestCrossSiteWriteGate(t *testing.T) {
	p := newTestPanel()
	do := func(method, path string, hdr map[string]string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer test-key")
		for k, v := range hdr {
			if k == "Host" {
				req.Host = v
				continue
			}
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec.Code
	}
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"cross-site sec-fetch", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"cross-site origin", map[string]string{"Origin": "https://evil.example"}, 403},
		{"null origin", map[string]string{"Origin": "null"}, 403},
		{"referer other host", map[string]string{"Referer": "https://evil.example/x"}, 403},
		{"same-origin sec-fetch with rewritten host", map[string]string{
			"Sec-Fetch-Site": "same-origin", "Origin": "https://panel.example", "Host": "127.0.0.1:7863",
		}, 404},
		{"no evidence (curl)", nil, 404},
		{"same host origin", map[string]string{"Origin": "http://127.0.0.1:7863", "Host": "127.0.0.1:7863"}, 404},
	}
	for _, c := range cases {
		if got := do("POST", "/panel/api/nonexistent", c.hdr); got != c.want {
			t.Errorf("%s: status=%d want %d", c.name, got, c.want)
		}
	}
	// GET 不受跨站闸影响
	if got := do("GET", "/panel/api/nonexistent", map[string]string{"Origin": "https://evil.example"}); got == 403 {
		t.Errorf("GET 不应被跨站闸拦")
	}
}

// 面板 API 必须 no-store（含密钥/令牌），静态资源仍保持 no-cache（配 ETag 304）。
func TestPanelAPINoStore(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/panel/api/nonexistent", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	p.ServeHTTP(rec, req)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("API Cache-Control=%q want no-store", got)
	}
}
