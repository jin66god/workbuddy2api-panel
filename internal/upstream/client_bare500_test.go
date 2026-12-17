package upstream

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestHasAnyBusinessCode(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"code":11353,"msg":"boom"}`, true},
		{`{"code":10000,"data":{"code":14003}}`, true},
		{`{"code":0,"msg":"ok"}`, false},
		{`{"error":{"message":"internal"}}`, false},
		{`upstream gateway error`, false},
		{``, false},
	}
	for _, c := range cases {
		if got := HasAnyBusinessCode(c.body); got != c.want {
			t.Errorf("HasAnyBusinessCode(%q)=%v want %v", c.body, got, c.want)
		}
	}
}

// 裸 500（无业务码）标 Bare500 供调用方只换号不罚号；带业务码的 500 不标。
// 401 错误文案带上响应头里的 WWW-Authenticate，供刷新鉴别网关拦截 vs 凭证吊销。
func TestJSONRawBare500AndWWWAuthenticate(t *testing.T) {
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/401") {
			resp := jsonResp(401, "Unauthorized")
			resp.Header.Set("WWW-Authenticate", `Bearer realm="workbuddy"`)
			return resp, nil
		}
		if strings.Contains(r.URL.Path, "/500code") {
			return jsonResp(500, `{"code":11353,"msg":"boom"}`), nil
		}
		return jsonResp(500, "upstream gateway error"), nil
	})
	req, _ := http.NewRequest("POST", "https://billing.example/401", nil)
	_, _, err := c.doJSONRaw(req)
	var ue *Error
	if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "WWW-Authenticate:") || !strings.Contains(ue.Msg, `realm="workbuddy"`) {
		t.Fatalf("401 错误应带 WWW-Authenticate 摘要, got %v", err)
	}
	req, _ = http.NewRequest("POST", "https://billing.example/500", nil)
	_, _, err = c.doJSONRaw(req)
	if !errors.As(err, &ue) || !ue.Bare500 {
		t.Fatalf("裸 500 应标 Bare500=true, got %+v", err)
	}
	req, _ = http.NewRequest("POST", "https://billing.example/500code", nil)
	_, _, err = c.doJSONRaw(req)
	if !errors.As(err, &ue) || ue.Bare500 {
		t.Fatalf("带业务码 500 不应标 Bare500, got %+v", err)
	}
}
