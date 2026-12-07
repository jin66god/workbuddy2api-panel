package main

import (
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
)

// TestDecorateAuthURL 授权链接补桌面端 version 参数（与面板登录链路同口径）。
func TestDecorateAuthURL(t *testing.T) {
	got := decorateAuthURL("https://www.workbuddy.cn/login?platform=workbuddy&state=abc")
	if !strings.Contains(got, "version="+loginsite.ClientVersionWorkBuddyCN) {
		t.Errorf("got %q, want version=%s", got, loginsite.ClientVersionWorkBuddyCN)
	}
	if !strings.Contains(got, "state=abc") {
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

// TestLoginClientVersion CLI 兜底常量仍在，站点 UA 由 loginsite 按站点提供。
func TestLoginClientVersion(t *testing.T) {
	if loginsite.ClientVersion != "2.181.0" {
		t.Fatalf("ClientVersion=%s want 2.181.0", loginsite.ClientVersion)
	}
	if loginsite.ClientUA != "CLI/2.181.0 CodeBuddy/2.181.0" {
		t.Errorf("ClientUA=%q", loginsite.ClientUA)
	}
}
