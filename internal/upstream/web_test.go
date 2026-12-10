package upstream

import (
	"io"
	"net/http"
)

// serveWebLogin 测试辅助：为成长中心族的网页登录态兜底（一次性登录码 + client-login
// 种 session Cookie）。各测试的 handler 开头调用，命中就返回 true。
func serveWebLogin(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/v2/plugin/device/auth/code":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"deviceCode":"testcode1234"}}`)
		return true
	case "/console/client-login":
		http.SetCookie(w, &http.Cookie{Name: webSessionCookie, Value: "test-session", Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
		return true
	}
	return false
}
