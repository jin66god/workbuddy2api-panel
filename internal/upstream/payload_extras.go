// payload_extras.go 出站 chat body 的客户端形态字段：cache_retention / reasoning_summary / extra_vars。
//
// 三条规则（与官方客户端 5.13.x 实现逐条对齐，均「缺才补、已有不动」）：
//
//  1. cache_retention —— 客户端 resolveCacheRetention() 缺省 "long"。官方每个 chat 请求都带。
//  2. reasoning_summary —— 客户端 injectReasoningSummaryIfNeeded()：enableThinking() ||
//     reasoning_effort / reasoningEffort 为字符串 || reasoning.effort 为字符串，
//     且 body 尚无 reasoning_summary 时写 "auto"。
//  3. extra_vars —— {initiator, interactionType:"prompt", harnessMetadata: JSON 字符串}：
//     harnessMetadata 形态 {"schemaVersion":1,"harnessVersion":"<CLI 版本>","stepIndex":0,
//     "contextWindowId":"<UUIDv7>","agent":{"depth":0}}。
//
// 边界（不伪造 / 不覆盖）：客户端已带同名键一律不动；contextWindowId 按会话键派生
// （同一会话稳定）；harnessVersion 取本网关出站 CLI 版本（与 UA 的 CLI/ 段同源）。
package upstream

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const defaultCacheRetention = "long"

// procStartMs 进程启动毫秒时间：派生 contextWindowId 的 UUIDv7 时间字段用它。
var procStartMs = time.Now().UnixMilli()

type harnessMetadata struct {
	SchemaVersion   int                 `json:"schemaVersion"`
	HarnessVersion  string              `json:"harnessVersion"`
	StepIndex       int                 `json:"stepIndex"`
	ContextWindowID string              `json:"contextWindowId"`
	Agent           harnessMetadataAgnt `json:"agent"`
}

type harnessMetadataAgnt struct {
	Depth int `json:"depth"`
}

// injectClientExtras 在已解析的出站 body 上补三条客户端形态字段。
// legacyCN=true 时（国内 5.3.8 老客户端形状）不补 extra_vars：5.3.8 的 CLI
// 没有 harnessMetadata，extra_vars 只用于 growthEvent。
func injectClientExtras(obj map[string]any, cliVersion, convKey, convReqID string, legacyCN bool) {
	if obj == nil {
		return
	}
	if _, has := obj["cache_retention"]; !has {
		obj["cache_retention"] = defaultCacheRetention
	}
	if _, has := obj["reasoning_summary"]; !has && reasoningRequested(obj) {
		obj["reasoning_summary"] = "auto"
	}
	if !legacyCN {
		if _, has := obj["extra_vars"]; !has {
			obj["extra_vars"] = buildClientExtraVars(obj, cliVersion, convKey, convReqID)
		}
	}
}

// injectClientExtrasBody 对序列化后的 body 施加 injectClientExtras（缺字段才重写）。
func injectClientExtrasBody(body []byte, cliVersion, convKey, convReqID string, legacyCN bool) []byte {
	if len(body) == 0 {
		return body
	}
	var probe map[string]any
	if err := json.Unmarshal(body, &probe); err != nil {
		return body
	}
	_, hasRet := probe["cache_retention"]
	_, hasSum := probe["reasoning_summary"]
	_, hasVars := probe["extra_vars"]
	if hasRet && hasSum && (hasVars || legacyCN) {
		return body
	}
	injectClientExtras(probe, cliVersion, convKey, convReqID, legacyCN)
	out, err := json.Marshal(probe)
	if err != nil {
		return body
	}
	return out
}

// reasoningRequested 复刻客户端 injectReasoningSummaryIfNeeded 的开启判据。
func reasoningRequested(obj map[string]any) bool {
	for _, k := range []string{"reasoning_effort", "reasoningEffort"} {
		if _, ok := obj[k].(string); ok {
			return true
		}
	}
	if r, ok := obj["reasoning"].(map[string]any); ok {
		if _, ok := r["effort"].(string); ok {
			return true
		}
	}
	if th, ok := obj["thinking"].(map[string]any); ok {
		if typ, _ := th["type"].(string); strings.EqualFold(strings.TrimSpace(typ), "enabled") {
			return true
		}
	}
	return false
}

func buildClientExtraVars(obj map[string]any, cliVersion, convKey, convReqID string) map[string]any {
	if cliVersion == "" {
		cliVersion = defaultCliVersionCN
	}
	raw, err := json.Marshal(harnessMetadata{
		SchemaVersion:   1,
		HarnessVersion:  cliVersion,
		StepIndex:       0,
		ContextWindowID: contextWindowIDFor(convKey, convReqID),
		Agent:           harnessMetadataAgnt{Depth: 0},
	})
	if err != nil {
		return nil
	}
	return map[string]any{
		"harnessMetadata": string(raw),
		"initiator":       trailingInitiator(obj),
		"interactionType": "prompt",
	}
}

func trailingInitiator(obj map[string]any) string {
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return "user"
	}
	last, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return "user"
	}
	if role, _ := last["role"].(string); strings.EqualFold(strings.TrimSpace(role), "user") {
		return "user"
	}
	return "agent"
}

// contextWindowIDFor 派生上下文窗口 ID（UUIDv7 形态，同一会话稳定）。
func contextWindowIDFor(convKey, convReqID string) string {
	seed := convKey
	if seed == "" {
		seed = convReqID
	}
	if seed == "" {
		seed = "\x00no-conversation"
	}
	sum := sha256.Sum256([]byte("wb2a:ctxwin:" + seed))
	var b [16]byte
	ms := uint64(procStartMs)
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	copy(b[6:], sum[:10])
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
