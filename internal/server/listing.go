package server

import (
	"net/http"
	"strings"
)

// Anthropic 形状的 GET /v1/models。
//
// 同一个端点两种协议共用：OpenAI 系客户端要 object:list + data[]，Anthropic SDK /
// Claude Code 的 models.list() 要 type/display_name/created_at + has_more/first_id/
// last_id。按 anthropic-version 头或 `?beta` 参数区分请求方。
//
// 刻意不加「带 x-api-key 就算 Anthropic」：OpenAI 形状的客户端也可能用 x-api-key
// 携带密钥，判据放宽会让它们突然收到解析不了的响应；官方 Anthropic SDK 必定带
// anthropic-version。
//
// 不内置 Claude 模型别名表：本仓模型列表只有真实目录这一个来源，写死一张
// claude-* 表会变成第二个事实源，配置里没有的名字列出来也调不通。

// anthropicModelCreatedAt 固定时间戳：上游目录没有 created 字段，Anthropic 只要求
// 是 RFC3339 串；不按请求时间生成——同一份目录每次列的 created_at 必须稳定。
const anthropicModelCreatedAt = "2025-01-01T00:00:00Z"

// wantsAnthropicModelShape 报告这次 /v1/models 是否按 Anthropic 形状回。
func wantsAnthropicModelShape(r *http.Request) bool {
	if r.Header.Get("anthropic-version") != "" {
		return true
	}
	return r.URL.Query().Has("beta")
}

// anthropicModelList 把 modelList 的条目映射成 Anthropic ListModelsResponse 形状。
//
// id 保留 cn: / global: 前缀：那是网关的路由信息（resolveModel），剥掉后 global:
// 模型会被裸名送到 cn（11102）。这些 id 原样回传 /v1/messages 可用。
//
// limit / after_id 不实现分页：上游同样忽略，has_more 恒 false，客户端一次拿全量。
func anthropicModelList(entries []map[string]any) map[string]any {
	data := make([]map[string]any, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		id, _ := e["id"].(string)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name, _ := e["name"].(string)
		if strings.TrimSpace(name) == "" {
			name = id
		}
		data = append(data, map[string]any{
			"type":         "model",
			"id":           id,
			"display_name": name,
			"created_at":   anthropicModelCreatedAt,
		})
	}
	body := map[string]any{
		"data":     data,
		"has_more": false,
		"first_id": nil,
		"last_id":  nil,
	}
	if len(data) > 0 {
		body["first_id"] = data[0]["id"]
		body["last_id"] = data[len(data)-1]["id"]
	}
	return body
}
