package upstream

import (
	"net/http"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// chatHeadersFor 只调 ChatHeaders（纯头注入、无网络），返回出站头快照。
func chatHeadersFor(t *testing.T, a *auth.Auth, meta ChatMeta) http.Header {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "https://www.workbuddy.cn/v2/chat/completions", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	(&Client{}).ChatHeaders(req, a, "203.0.113.9", meta)
	return req.Header
}

// TestLinkHeadersSessionStable 链路族按会话稳定：同 (账号, 会话源) 的 trace 与父 span
// 恒定、span 每次调用新值——真机同一条 chat flow 内就是这个形态。
//
// 为什么必须如此：此前每条出站都新造 trace，同一条用户链路在上游被拆成 N 条互不
// 相干的链路，是比格式更明显的自造痕迹。
func TestLinkHeadersSessionStable(t *testing.T) {
	cn := &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-cn"}
	meta := ChatMeta{ConversationID: "conv-1", ConvSource: "sess-1"}

	h1 := chatHeadersFor(t, cn, meta)
	h2 := chatHeadersFor(t, cn, meta)

	if h1.Get("X-Trace-ID") == "" || h1.Get("X-Trace-ID") != h2.Get("X-Trace-ID") {
		t.Fatalf("同会话 trace 必须恒定：%q vs %q", h1.Get("X-Trace-ID"), h2.Get("X-Trace-ID"))
	}
	if got := len(h1.Get("X-Trace-ID")); got != 32 {
		t.Errorf("trace 长度 = %d want 32 hex", got)
	}
	if h1.Get("X-B3-TraceId") != h1.Get("X-Trace-ID") {
		t.Errorf("B3 TraceId 必须跟随 X-Trace-ID：%q vs %q",
			h1.Get("X-B3-TraceId"), h1.Get("X-Trace-ID"))
	}
	if p1, p2 := h1.Get("X-B3-ParentSpanId"), h2.Get("X-B3-ParentSpanId"); p1 == "" || p1 != p2 {
		t.Errorf("同会话父 span 必须恒定：%q vs %q", p1, p2)
	}
	if got := len(h1.Get("X-B3-ParentSpanId")); got != 16 {
		t.Errorf("父 span 长度 = %d want 16 hex", got)
	}
	if s1, s2 := h1.Get("X-B3-SpanId"), h2.Get("X-B3-SpanId"); s1 == "" || s1 == s2 {
		t.Errorf("span 每次调用必须新值：%q vs %q", s1, s2)
	}
	if got := len(h1.Get("X-B3-SpanId")); got != 16 {
		t.Errorf("span 长度 = %d want 16 hex", got)
	}
}

// TestLinkHeadersPerAccountIsolation 同一会话源打在不同账号上必须分属不同链路，
// 否则两个号的流量在上游被串成一条。
func TestLinkHeadersPerAccountIsolation(t *testing.T) {
	m := ChatMeta{ConversationID: "conv-1", ConvSource: "sess-1"}
	a := chatHeadersFor(t, &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-a"}, m)
	b := chatHeadersFor(t, &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-b"}, m)
	if a.Get("X-Trace-ID") == b.Get("X-Trace-ID") {
		t.Fatal("不同账号同会话源派生出了同一条 trace")
	}
	if a.Get("X-B3-ParentSpanId") == b.Get("X-B3-ParentSpanId") {
		t.Fatal("不同账号同会话源派生出了同一个父 span")
	}
}

// TestLinkHeadersInboundTraceWins 入站透传优先：客户端自己给了 trace 就尊重它。
func TestLinkHeadersInboundTraceWins(t *testing.T) {
	const in = "0ece3294f88c4ec5a02e78547617f874"
	h := chatHeadersFor(t, &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-cn"},
		ChatMeta{ConversationID: "c", ConvSource: "s", TraceID: in})
	if got := h.Get("X-Trace-ID"); got != in {
		t.Fatalf("X-Trace-ID = %q want 入站透传值 %q", got, in)
	}
	if got := h.Get("X-B3-TraceId"); got != in {
		t.Fatalf("X-B3-TraceId = %q want %q", got, in)
	}
}

// TestLinkHeadersNoSessionFallback 无会话源（面板任务 / 零值 meta）时退回请求级随机，
// 且不 panic、长度仍合规。
func TestLinkHeadersNoSessionFallback(t *testing.T) {
	h1 := chatHeadersFor(t, &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-cn"}, ChatMeta{})
	h2 := chatHeadersFor(t, &auth.Auth{Domain: "www.workbuddy.cn", UID: "u-cn"}, ChatMeta{})
	if len(h1.Get("X-Trace-ID")) != 32 || len(h1.Get("X-B3-ParentSpanId")) != 16 {
		t.Fatalf("无会话源时长度不合规：trace=%q parent=%q",
			h1.Get("X-Trace-ID"), h1.Get("X-B3-ParentSpanId"))
	}
	if h1.Get("X-Trace-ID") == h2.Get("X-Trace-ID") {
		t.Fatal("无会话源时 trace 不应跨请求相同")
	}
}
