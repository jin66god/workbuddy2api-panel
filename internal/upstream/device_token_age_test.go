package upstream

import (
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeV3Token(mode byte, issued time.Time, extra int) string {
	raw := make([]byte, 9+extra)
	raw[0] = mode
	binary.BigEndian.PutUint64(raw[1:9], uint64(issued.UnixMilli()))
	for i := 9; i < len(raw); i++ {
		raw[i] = byte(i)
	}
	return "v3:" + base64.StdEncoding.EncodeToString(raw)
}

func TestParseDeviceTokenHeader(t *testing.T) {
	ts := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	tok := makeV3Token(0x00, ts, 20)
	got, dg := parseDeviceTokenHeader(tok)
	if dg || !got.Equal(ts) {
		t.Fatalf("parse = %s dg=%v want %s", got, dg, ts)
	}
	// 带 # 分段后缀的真实形态仍可解析。
	if got2, _ := parseDeviceTokenHeader(tok + "#0#" + base64.StdEncoding.EncodeToString([]byte("sig"))); !got2.Equal(ts) {
		t.Fatalf("分段后缀解析失败: %s", got2)
	}
	// 离线降级态（首字节 0x01 且解码 >= 273B）。
	dgTok := makeV3Token(0x01, ts, 270)
	if _, dg := parseDeviceTokenHeader(dgTok); !dg {
		t.Fatal("0x01 长包应标记 downgraded")
	}
	if _, dg := parseDeviceTokenHeader("not-v3"); dg {
		t.Fatal("非 v3 不应标记")
	}
}

func TestDeviceTokenMaxAgeHardStop(t *testing.T) {
	now := time.Now()
	old := makeV3Token(0x00, now.Add(-8*time.Minute), 16)
	fresh := makeV3Token(0x00, now.Add(-1*time.Minute), 16)
	if !deviceTokenStale(old, time.Time{}, now, 5*time.Minute) {
		t.Fatal("签发 8 分钟的令牌在 5m 阈值下应判超期")
	}
	if deviceTokenStale(fresh, time.Time{}, now, 5*time.Minute) {
		t.Fatal("签发 1 分钟的令牌不应判超期")
	}
	if deviceTokenStale(old, time.Time{}, now, 0) {
		t.Fatal("maxAge=0 应关闭检查")
	}
	// 非 v3 令牌退回动态来源更新时间。
	if !deviceTokenStale("plain-token", now.Add(-8*time.Minute), now, 5*time.Minute) {
		t.Fatal("非 v3 令牌应按更新时间判超期")
	}
}

func TestResolveDeviceTokenHonorsMaxAge(t *testing.T) {
	now := time.Now()
	c := &Client{}
	c.SetDeviceTokenMaxAge(5 * time.Minute)
	c.SetDeviceTokenConfig(makeV3Token(0x00, now.Add(-8*time.Minute), 16), "", false, 65536)
	if got := c.resolveDeviceToken(nil); got != "" {
		t.Fatalf("超期静态令牌应硬作废，got len=%d", len(got))
	}
	fresh := makeV3Token(0x00, now.Add(-1*time.Minute), 16)
	c.SetDeviceTokenConfig(fresh, "", false, 65536)
	c.SetDeviceTokenMaxAge(5 * time.Minute)
	if got := c.resolveDeviceToken(nil); got != fresh {
		t.Fatal("未超期令牌应正常返回")
	}
	c.SetDeviceTokenMaxAge(0)
	if got := c.resolveDeviceToken(nil); got != fresh {
		t.Fatal("关闭检查后应返回令牌")
	}
}

func TestDeviceTokenFileJSONAndMaxAge(t *testing.T) {
	dir := t.TempDir()
	resetDeviceTokenFileCache()
	tok := makeV3Token(0x00, time.Now().Add(-10*time.Minute), 16)
	path := filepath.Join(dir, "token.json")
	if err := os.WriteFile(path, []byte(`{"token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{}
	c.SetDeviceTokenConfig("", path, false, 65536)
	if got := c.resolveDeviceToken(nil); got != tok {
		t.Fatalf("JSON 令牌文件应解析出 token 字段，got %q", got)
	}
	// 文件 mtime 设为 10 分钟前：开启 maxAge 后应硬作废。
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	resetDeviceTokenFileCache()
	c.SetDeviceTokenMaxAge(5 * time.Minute)
	if got := c.resolveDeviceToken(nil); got != "" {
		t.Fatalf("超期文件令牌应硬作废，got len=%d", len(got))
	}
}
