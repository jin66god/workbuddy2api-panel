package panel

import (
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
)

// TestDecorateAuthURL 授权链接补桌面端 version 参数：缺失则补、已有则不动、
// 非法 URL 原样返回（不阻断登录）。
func TestDecorateAuthURL(t *testing.T) {
	got := decorateAuthURL("https://www.workbuddy.cn/login?platform=workbuddy&state=abc")
	if !strings.Contains(got, "version="+loginsite.ClientVersionWorkBuddyCN) {
		t.Errorf("got %q, want version=%s", got, loginsite.ClientVersionWorkBuddyCN)
	}
	if !strings.Contains(got, "state=abc") || !strings.Contains(got, "platform=workbuddy") {
		t.Errorf("原有参数被破坏: %q", got)
	}

	keep := "https://example.com/login?version=9.9.9"
	if got := decorateAuthURL(keep); !strings.Contains(got, "version=9.9.9") {
		t.Errorf("已带 version 不应覆盖: got %q", got)
	}

	bad := "://bad"
	if got := decorateAuthURL(bad); got != bad {
		t.Errorf("非法 URL 应原样返回: got %q want %q", got, bad)
	}
}

// TestLoginClientUA CLI 兜底 UA 与 ClientVersion 同源（站点 UA 另由 loginsite 提供）。
func TestLoginClientUA(t *testing.T) {
	if clientVersion != "2.176.0" {
		t.Fatalf("clientVersion=%s want 2.176.0", clientVersion)
	}
	want := "CLI/2.176.0 CodeBuddy/2.176.0"
	if clientUA != want {
		t.Errorf("clientUA=%q want %q", clientUA, want)
	}
}
