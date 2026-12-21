package loginsite

import (
	"net/url"
	"testing"
)

// TestStateHeadersIncludeDeviceProfile 钉住国内 auth/state 的设备画像头：
// X-Requested-With、同值的一对 X-Device-Id / X-Channel-Device-Id、X-Device-Name；
// 国际版不发国内设备画像头。
func TestStateHeadersIncludeDeviceProfile(t *testing.T) {
	cn := For(SiteCN)
	h := cn.HeadersForState("")
	if h["X-Requested-With"] != "XMLHttpRequest" {
		t.Fatalf("X-Requested-With=%q", h["X-Requested-With"])
	}
	if h["X-Device-Id"] == "" || h["X-Device-Id"] != h["X-Channel-Device-Id"] {
		t.Fatalf("X-Device-Id/X-Channel-Device-Id 应为同一非空值: %q / %q", h["X-Device-Id"], h["X-Channel-Device-Id"])
	}
	if got, want := h["X-Device-Name"], url.PathEscape(loginDeviceName); got != want {
		t.Fatalf("X-Device-Name=%q want %q", got, want)
	}
	// 同一账号两次 login/start 应生成不同的设备标识。
	if h2 := cn.HeadersForState(""); h2["X-Device-Id"] == h["X-Device-Id"] {
		t.Fatal("X-Device-Id 不应在多次登录间复用")
	}

	gl := For(SiteIntl)
	gh := gl.HeadersForState("")
	if _, ok := gh["X-Device-Id"]; ok {
		t.Fatalf("国际版不应发 X-Device-Id: %q", gh["X-Device-Id"])
	}
	if gh["X-Requested-With"] != "XMLHttpRequest" {
		t.Fatalf("国际版公共头应带 X-Requested-With")
	}
}
