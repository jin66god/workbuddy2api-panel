// refresh_401_guard_test.go 「刷新签发令牌仍被 401」防抖护栏的回调/失效语义。

package upstream

import (
	"net/http"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 刷新成功后当前令牌组进入「刚签发（未确认）」窗口；换入新令牌或换账号不命中。
func TestRefreshJustIssuedAfterSuccess(t *testing.T) {
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return jsonResp(200, `{"code":0,"msg":"ok","data":{"accessToken":"at1","refreshToken":"rt1","expiresIn":3600}}`), nil
	})
	a := &auth.Auth{UID: "uid-guard", AccessToken: "at0", RefreshToken: "rt0", ExpiresAt: 1}
	if c.RefreshJustIssued(a) {
		t.Fatal("刷新前不应处于刚签发窗口")
	}
	if err := c.RefreshToken(a); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if !c.RefreshJustIssued(a) {
		t.Fatal("刷新成功后应命中刚签发窗口")
	}
	// 重新登录/导入换入新令牌后，旧记录按令牌值比对自然失效。
	relogin := &auth.Auth{UID: "uid-guard", AccessToken: "at-login", RefreshToken: "rt-login", ExpiresAt: 1}
	if c.RefreshJustIssued(relogin) {
		t.Fatal("换入新令牌后不应再命中旧记录")
	}
	// 别的账号不受影响。
	other := &auth.Auth{UID: "uid-other", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 1}
	if c.RefreshJustIssued(other) {
		t.Fatal("别的账号不应命中")
	}
}

// 刷新后重发仍 401 的防抖：只记与实际请求令牌一致的拒绝，换新令牌后解除。
func TestRefreshAfter401CoolingRecord(t *testing.T) {
	c := &Client{}
	a := &auth.Auth{UID: "uid-rej", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: 1}
	if c.RefreshAfter401Cooling(a) {
		t.Fatal("初始不应在防抖窗口")
	}
	// 失败请求用的 token 与当前令牌不一致（令牌已被再次换新）→ 不记。
	c.NoteRefreshAfter401Rejected(a, "at-old")
	if c.RefreshAfter401Cooling(a) {
		t.Fatal("rejected 与当前令牌不一致时不应记入")
	}
	c.NoteRefreshAfter401Rejected(a, "at-new")
	if !c.RefreshAfter401Cooling(a) {
		t.Fatal("记入后应处于防抖窗口")
	}
	// 换入新令牌（重登/再次刷新）后解除。
	relogin := &auth.Auth{UID: "uid-rej", AccessToken: "at-next", RefreshToken: "rt-next", ExpiresAt: 1}
	if c.RefreshAfter401Cooling(relogin) {
		t.Fatal("换入新令牌后应解除防抖")
	}
	// 别的账号不受影响。
	other := &auth.Auth{UID: "uid-other2", AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: 1}
	if c.RefreshAfter401Cooling(other) {
		t.Fatal("防抖不应影响别的账号")
	}
	// 同一组令牌重复记录不延长窗口（第二次调用不再打日志）。
	c.NoteRefreshAfter401Rejected(a, "at-new")
}
