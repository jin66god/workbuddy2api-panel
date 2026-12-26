// scope_meta_test.go 会话头族按账号隔离（ChatMeta.ForAccount）的回归。

package upstream

import (
	"net/http"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func TestChatMetaForAccountIsolatesIDs(t *testing.T) {
	base := ChatMeta{
		ConversationID:        "conv-client-1",
		ConversationRequestID: "0123456789abcdef0123456789abcdef",
		TraceID:               "fedcba9876543210fedcba9876543210",
		ConvSource:            "bind-1",
		AgentType:             "auxiliary",
	}
	a1 := base.ForAccount("uid-1")
	a1again := base.ForAccount("uid-1")
	a2 := base.ForAccount("uid-2")

	if a1 != a1again {
		t.Fatalf("同账号两次派生不稳定: %+v vs %+v", a1, a1again)
	}
	if a1.ConversationID == a2.ConversationID {
		t.Fatalf("跨账号复用同一个 X-Conversation-ID: %s", a1.ConversationID)
	}
	if a1.ConversationRequestID == a2.ConversationRequestID {
		t.Fatalf("跨账号复用同一个 X-Conversation-Request-ID: %s", a1.ConversationRequestID)
	}
	if a1.TraceID == a2.TraceID {
		t.Fatalf("跨账号复用同一个 X-Trace-ID: %s", a1.TraceID)
	}
	for _, v := range []string{a1.ConversationID, a2.ConversationID} {
		if v == base.ConversationID {
			t.Fatalf("出站会话 ID 不应原样透传客户端值: %s", v)
		}
		if !isUUIDv7(v) {
			t.Fatalf("X-Conversation-ID 应为带连字符 UUIDv7，实际 %q", v)
		}
	}
	for _, v := range []string{a1.ConversationRequestID, a2.ConversationRequestID, a1.TraceID, a2.TraceID} {
		if !isHex32(v) {
			t.Fatalf("期望 32 位 hex，实际 %q", v)
		}
	}
	// 其它字段原样保留；原 meta 不被改写。
	if a1.ConvSource != base.ConvSource || a1.AgentType != base.AgentType || a1.HeaderBudget != base.HeaderBudget {
		t.Fatalf("非会话字段被改动: %+v", a1)
	}
	if base.ConversationID != "conv-client-1" || base.TraceID != "fedcba9876543210fedcba9876543210" {
		t.Fatalf("ForAccount 不应改写原 meta: %+v", base)
	}
	// 空值 / 空 uid 原样返回（不伪造）。
	if got := (ChatMeta{}).ForAccount("uid-1"); got != (ChatMeta{}) {
		t.Fatalf("空 meta 不应派生: %+v", got)
	}
	if got := base.ForAccount(""); got != base {
		t.Fatalf("空 uid 应原样返回: %+v", got)
	}
}

func TestChatHeadersIsolateConversationIDsAcrossAccounts(t *testing.T) {
	c := &Client{}
	base := ChatMeta{ConversationID: "conv-A", ConversationRequestID: "turn-A", TraceID: "trace-A", ConvSource: "bind-A"}
	u1 := &auth.Auth{UID: "uid-1", AccessToken: "at-1"}
	u2 := &auth.Auth{UID: "uid-2", AccessToken: "at-2"}

	h := func(a *auth.Auth) http.Header {
		req, _ := http.NewRequest(http.MethodPost, "https://copilot.tencent.com/v2/chat/completions", nil)
		c.ChatHeaders(req, a, "", base.ForAccount(a.UID))
		return req.Header
	}
	h1, h1again, h2 := h(u1), h(u1), h(u2)
	for _, k := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Trace-ID", "X-Root-Request-ID"} {
		if h1.Get(k) == "" {
			t.Fatalf("%s 未注入", k)
		}
		if h1.Get(k) == h2.Get(k) {
			t.Fatalf("%s 跨账号相同: %s", k, h1.Get(k))
		}
		if h1.Get(k) != h1again.Get(k) {
			t.Fatalf("%s 同账号不稳定: %q vs %q", k, h1.Get(k), h1again.Get(k))
		}
	}
	// baggage 的会话/轮次成员应跟随该账号的隔离值。
	b1, b2 := h1.Get("baggage"), h2.Get("baggage")
	if !strings.Contains(b1, "codebuddy.session_id="+h1.Get("X-Conversation-ID")) {
		t.Fatalf("baggage 未跟随隔离后的会话 ID: %s", b1)
	}
	if !strings.Contains(b2, "codebuddy.conversation_request_id="+h2.Get("X-Conversation-Request-ID")) {
		t.Fatalf("baggage 未跟随隔离后的轮次 ID: %s", b2)
	}
}
