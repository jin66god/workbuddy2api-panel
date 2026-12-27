// rt_fingerprint.go 刷新令牌短指纹（日志关联 RT 轮换而不暴露令牌原文）。
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// rtFingerprint 返回刷新令牌的 12 位 SHA-256 短指纹（hex），用于日志关联
// 同一 RT 的轮换/被吊销链路，同时不泄露令牌正文。
func rtFingerprint(rt string) string {
	rt = strings.TrimSpace(rt)
	if rt == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rt))
	return hex.EncodeToString(sum[:6])
}
