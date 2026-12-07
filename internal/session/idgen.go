// idgen.go 客户端同形态 ID 生成（会话头族 / 链路族）。

package session

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"time"
)

// NewTimeOrderedID 生成官方客户端同形态的 UUIDv7（36 字符、带横线、首 48 bit 为毫秒时间）。
//
// 为什么不能用 32 位无横线 hex：真机 X-Conversation-ID / acp-connection-id 恒为
// `01a1815d-dacf-75f1-…` 这种时间有序 uuid（第 13 位恒 7）。网关造一个无横线串，
// 头名一致、形态却与客户端相反，本身就是可判别痕迹。
func NewTimeOrderedID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	if _, err := cryptorand.Read(b[6:]); err != nil {
		// 熵源故障兜底：仍拼出合法 v7 形态，不 panic。
		for i := 6; i < 16; i++ {
			b[i] = byte(ms >> uint((i%6)*8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x70 // version 7
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// NewSpanID 生成 16 hex 的 B3 span id（每次调用独立随机）。
//
// 不能用 messageID[:16]：那是时间前缀，等于把「同一毫秒的多次调用」串成同一段，
// 真机 span 与 trace/request 毫无关系。
func NewSpanID() string {
	b := make([]byte, 8)
	if _, err := cryptorand.Read(b); err != nil {
		return fmt.Sprintf("%016x", rand.Uint64()|1)
	}
	return hex.EncodeToString(b)
}
