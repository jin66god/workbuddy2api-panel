// uuid.go 会话类头的稳定 UUIDv7 派生。

package upstream

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
)

// buildTimeOrderedUUID 由 (uid, conversation, purpose) 稳定派生一个 UUIDv7 形态的
// 36 字符值（48 bit 时间位 + 版本 7 + RFC 4122 变体位）。
//
// 为什么会话类 ID 必须 v7 而不是 v4：真机 X-Conversation-ID / acp-connection-id 恒为
// `01a1815d-dacf-75f1-…`（第 13 位恒 7）。派生分支若摆 v4 位，是与真机相反的形态特征。
//
// 稳定性与伪时间位：时间位不能取 time.Now()，否则同一 (账号, 会话) 每轮换值、前缀
// 缓存槽全废。故 48 bit 时间位也做成哈希派生的伪时间——锚定 2026-01-01、24 个月
// 窗口，落点由 sha256(uid|conv|purpose) 决定，同签名恒同值。
func buildTimeOrderedUUID(uid, conversation, purpose string) string {
	in := uid + "|" + conversation
	if purpose != "" {
		in += "|" + purpose
	}
	sum := sha256.Sum256([]byte(in))
	const (
		anchorMS = int64(1767225600000)                 // 2026-01-01T00:00:00Z
		windowMS = int64(24 * 30 * 24 * 60 * 60 * 1000) // ≈24 个月
	)
	ms := uint64(anchorMS + int64(binary.BigEndian.Uint64(sum[8:16])%uint64(windowMS)))
	var u [16]byte
	u[0] = byte(ms >> 40)
	u[1] = byte(ms >> 32)
	u[2] = byte(ms >> 24)
	u[3] = byte(ms >> 16)
	u[4] = byte(ms >> 8)
	u[5] = byte(ms)
	copy(u[6:], sum[:10])
	u[6] = (u[6] & 0x0f) | 0x70 // version 7
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// scopedConversationID 按 (账号, 客户端会话 id) 派生该账号专属的 X-Conversation-ID：
// 同账号内稳定（多轮与重试同值），换到别的账号得到该号自己的 UUIDv7——绝不把上一
// 账号的会话 id 带给新号（同一会话 id 短时间出现在两个 X-User-Id 下是明显的号池轮换特征）。
func scopedConversationID(uid, id string) string {
	if uid == "" || id == "" {
		return id
	}
	return buildTimeOrderedUUID(uid, id, "conv")
}

// scopedTurnID 同口径派生 X-Conversation-Request-ID / X-Root-Request-ID（32 hex）。
func scopedTurnID(uid, id string) string {
	if uid == "" || id == "" {
		return id
	}
	return stripDashes(buildTimeOrderedUUID(uid, id, "turn"))
}

// scopedTraceID 同口径派生 X-Trace-ID（32 hex）：入站透传的 trace 换号后不再是同一条。
func scopedTraceID(uid, id string) string {
	if uid == "" || id == "" {
		return id
	}
	sum := sha256.Sum256([]byte("wb2a:scoped-trace:" + uid + "|" + id))
	return hex.EncodeToString(sum[:16])
}

// scopedPromptCacheKey 按 (账号, 客户端显式 prompt_cache_key) 派生该账号专属值：
// 同账号内稳定复用（多轮/刷新重试保持前缀缓存），换到别的账号即为该号独立键，
// 绝不复用上一账号的缓存键。
func scopedPromptCacheKey(uid, id string) string {
	if uid == "" || id == "" {
		return id
	}
	return buildTimeOrderedUUID(uid, id, "cachekey")
}

// stripDashes 去掉 UUID 连字符，得到 32 位小写 hex 形态。
func stripDashes(id string) string { return strings.ReplaceAll(id, "-", "") }
