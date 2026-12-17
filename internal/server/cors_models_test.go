package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 本地页面跨域：localhost / 127.0.0.1 / ::1 直接放行；null / file:// / app://
// 只在启用 API Key 后放行（未鉴权网关不能给沙箱 iframe 读）；远端来源与 /panel/
// 一律不写 CORS 头；预检直接 204 但只在本地来源上带许可头。
func TestCORSLocalOriginGating(t *testing.T) {
	do := func(apiKey, path, origin, method string) *httptest.ResponseRecorder {
		h := NewHandler(Config{APIKey: apiKey})
		req := httptest.NewRequest(method, path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// localhost 主机名不需要 API Key 也放行（浏览器必在本机才会认成 localhost）。
	if got := do("", "/v1/unknown", "http://localhost:5173", "GET").Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("localhost ACAO=%q want origin", got)
	}
	// null / file:// 未启用 API Key：不放行。
	if got := do("", "/v1/unknown", "null", "GET").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未鉴权时 null 来源不应拿到 CORS 头，got %q", got)
	}
	if got := do("", "/v1/unknown", "file://", "GET").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未鉴权时 file:// 来源不应拿到 CORS 头，got %q", got)
	}
	// 启用 API Key 后三种「本机文件页」来源放行。
	for _, origin := range []string{"null", "file://", "app://local"} {
		if got := do("k", "/v1/unknown", origin, "GET").Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Fatalf("鉴权后 %s ACAO=%q want %q", origin, got, origin)
		}
	}
	// 远端来源永远不该拿到 CORS 头。
	if got := do("k", "/v1/unknown", "https://evil.example", "GET").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("远端来源不应拿到 CORS 头，got %q", got)
	}
	// 面板是管理面，同源访问，刻意不回 CORS。
	if got := do("k", "/panel/api/overview", "http://localhost:5173", "GET").Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("面板路径不应回 CORS 头，got %q", got)
	}
	// 预检：本地来源 204 且带许可头。
	rec := do("", "/v1/chat/completions", "http://localhost:5173", "OPTIONS")
	if rec.Code != 204 {
		t.Fatalf("预检状态码=%d want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Anthropic-Version") || !strings.Contains(got, "anthropic-dangerous-direct-browser-access") {
		t.Fatalf("Allow-Headers 缺 Anthropic 头: %q", got)
	}
	// 非本地来源预检：不写头，落路由（测不到业务路径即 404）。
	rec = do("", "/v1/chat/completions", "https://evil.example", "OPTIONS")
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("远端预检不应拿到 CORS 头")
	}
}

// /v1/models 在 anthropic-version 头或 ?beta 下回 Anthropic ListModelsResponse 形状；
// 普通请求仍是 object:list。undefined 别名表：只列真实目录条目。
func TestModelsAnthropicShape(t *testing.T) {
	// 保存并恢复全局模型缓存，避免影响同包其它用例。
	dynamicModelsCache.Lock()
	savedIDs, savedFetched, savedLF := dynamicModelsCache.ids, dynamicModelsCache.fetched, dynamicModelsCache.lastFail
	dynamicModelsCache.ids = nil
	dynamicModelsCache.fetched = time.Time{}
	dynamicModelsCache.lastFail = time.Time{}
	dynamicModelsCache.Unlock()
	defer func() {
		dynamicModelsCache.Lock()
		dynamicModelsCache.ids, dynamicModelsCache.fetched, dynamicModelsCache.lastFail = savedIDs, savedFetched, savedLF
		dynamicModelsCache.Unlock()
	}()
	up := newFakeUpstream(t, func(string) (int, string, bool) {
		return 200, `{"code":0,"data":{"models":[{"id":"m1","name":"Model One"},{"id":"m2"}],"agents":[{"name":"cli","models":["m1","m2"]}]}}`, false
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}), Upstream: up})

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	data, _ := body["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("anthropic data=%v want 2", body["data"])
	}
	byID := map[string]map[string]any{}
	for _, it := range data {
		m := it.(map[string]any)
		if id, _ := m["id"].(string); id != "" {
			byID[id] = m
		}
	}
	first, ok := byID["cn:m1"]
	if !ok || first["type"] != "model" || first["display_name"] != "Model One" {
		t.Fatalf("first=%v want type=model id=cn:m1 display_name=Model One", byID["cn:m1"])
	}
	if _, ok := first["created_at"].(string); !ok {
		t.Fatalf("created_at 缺失: %v", first)
	}
	if body["has_more"] != false || body["first_id"] == nil || body["last_id"] == nil {
		t.Fatalf("anthropic envelope=%v", body)
	}
	// 第二条没有 name → display_name 回落 id。
	second := byID["cn:m2"]
	if second == nil || second["display_name"] != "cn:m2" {
		t.Fatalf("display_name=%v want cn:m2", second["display_name"])
	}
	if body["first_id"] != data[0].(map[string]any)["id"] || body["last_id"] != data[len(data)-1].(map[string]any)["id"] {
		t.Fatalf("first_id/last_id 应与 data 首尾一致: %v", body)
	}

	// ?beta 也走 Anthropic 形状。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/models?beta=1", nil))
	json.Unmarshal(rec.Body.Bytes(), &body)
	if _, ok := body["first_id"]; !ok {
		t.Fatalf("?beta 应返回 Anthropic 形状: %v", body)
	}

	// 普通请求仍是 OpenAI 形状。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/models", nil))
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body["object"] != "list" {
		t.Fatalf("普通 /v1/models object=%v want list", body["object"])
	}
}
