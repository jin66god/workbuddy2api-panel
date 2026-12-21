package upstream

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestRefreshPersistsNewTokensBeforeReturning 钉住「刷新成功即落盘」：
// 上游已轮换 refreshToken 后，即使调用方还没来得及 SaveAtomic（或进程此时退出/写盘失败），
// 磁盘上也必须是新 RT；否则下次启动重放旧 RT 会被上游 12153 吊销整条令牌链。
func TestRefreshPersistsNewTokensBeforeReturning(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "workbuddy-uid-persist.json")
	a := &auth.Auth{UID: "uid-persist", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1, FilePath: fp}
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	// 不调用 SaveAtomicRetry：验证刷新内部已经落盘。
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("read auth file: %v", err)
	}
	disk, err := auth.Parse(raw)
	if err != nil {
		t.Fatalf("parse auth file: %v", err)
	}
	if disk.AccessToken != "at1" || disk.RefreshToken != "rt1" {
		t.Fatalf("disk tokens not persisted immediately: at=%q rt=%q", disk.AccessToken, disk.RefreshToken)
	}
}

// TestRefreshPersistsRotatedRefreshTokenOnAbnormalResponse 异常响应（缺新 accessToken）
// 但上游已轮换 refreshToken 时，仍必须落盘新 RT，否则旧 RT 重放即 12153。
func TestRefreshPersistsRotatedRefreshTokenOnAbnormalResponse(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "workbuddy-uid-rotated.json")
	a := &auth.Auth{UID: "uid-rotated", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1, FilePath: fp}
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"refreshToken":"rt-rotated"}}`), nil
	})
	if err := c.RefreshToken(a); err == nil {
		t.Fatal("RefreshToken should report error when accessToken is missing")
	}
	raw, err := os.ReadFile(fp)
	if err != nil {
		t.Fatalf("read auth file: %v", err)
	}
	disk, err := auth.Parse(raw)
	if err != nil {
		t.Fatalf("parse auth file: %v", err)
	}
	if disk.RefreshToken != "rt-rotated" {
		t.Fatalf("rotated refreshToken not persisted: rt=%q", disk.RefreshToken)
	}
}

// TestAdoptNewerTokensFromDiskRejectsOlderExpiry 磁盘凭证的到期时间比内存更早时，
// 视为历史写盘失败的残留旧凭证，不采纳（防止把内存倒退回旧 RT）。
func TestAdoptNewerTokensFromDiskRejectsOlderExpiry(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "workbuddy-uid-old.json")
	disk := &auth.Auth{UID: "uid-old", AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 100, FilePath: fp}
	if err := disk.SaveAtomic(); err != nil {
		t.Fatalf("seed save: %v", err)
	}
	mem := &auth.Auth{UID: "uid-old", AccessToken: "at-cur", RefreshToken: "rt-cur", ExpiresAt: 999, FilePath: fp}
	if adoptNewerTokensFromDisk(mem) {
		t.Fatal("older disk ExpiresAt must not be adopted")
	}
	if mem.RefreshToken != "rt-cur" || mem.AccessToken != "at-cur" {
		t.Fatalf("memory tokens changed unexpectedly: at=%q rt=%q", mem.AccessToken, mem.RefreshToken)
	}

	newer := &auth.Auth{UID: "uid-old", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: 2000, FilePath: fp}
	if err := newer.SaveAtomic(); err != nil {
		t.Fatalf("save newer: %v", err)
	}
	if !adoptNewerTokensFromDisk(mem) {
		t.Fatal("newer disk tokens should be adopted")
	}
	if mem.RefreshToken != "rt-new" || mem.AccessToken != "at-new" {
		t.Fatalf("memory not updated: at=%q rt=%q", mem.AccessToken, mem.RefreshToken)
	}
}
