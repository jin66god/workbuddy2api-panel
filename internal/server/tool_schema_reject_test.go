package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestToolSchemaRejectedIsRequestLevel 钉住「工具定义/工具历史被上游拒收」这一类
// 确定性请求错误：立即回 400 + 明确 code，**不轮转、不罚号**。
//
// 回归的是这样一条链路：11129（schema 形态不合规）/ 11152（工具名不合规或重名）/
// 11148（tool_calls 与 tool 结果不匹配）/ 11133（模型供应商拒绝参数）此前都没登记，
// 统一落 Classify 的通用 4xx 兜底 → ErrClient → 每个健康号白记一笔连败（达阈降权
// 出池）并把整池轮转一遍，末端 503 no_healthy_account。客户端拿到「账号暂时不可用、
// 稍后重试」，对必然失败的请求反复重发；运维按 503 去查账号，查到的却是一池健康号。
//
// 判据三条缺一不可：状态码 400（不是 503）、code 指明是请求侧问题、上游只被打一次
// （轮转没发生）。罚号用 SetDegrade(1) 取证：阈值压到 1 后，只要喂过连败，下一次
// Pick 就会拿不到这个号。
func TestToolSchemaRejectedIsRequestLevel(t *testing.T) {
	auth.SetGlobalEnabled(true)
	t.Cleanup(func() { auth.SetGlobalEnabled(true) })

	cases := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantCalls int
	}{
		{
			name:      "11129 schema 形态不合规",
			status:    400,
			body:      `{"code":11129,"msg":"invalid_function_call_parameters: tools[0].parameters.type: null","displayTips":{"zh":"工具定义不合规"}}`,
			wantCode:  "bad_params",
			wantCalls: 1,
		},
		{
			name:      "11152 工具名不合规",
			status:    400,
			body:      `{"code":11152,"msg":"duplicated tool name: fs.read","displayTips":{"zh":"工具名称不规范"}}`,
			wantCode:  "bad_params",
			wantCalls: 1,
		},
		{
			name:      "11148 tool 结果不匹配",
			status:    400,
			body:      `{"code":11148,"msg":"tool calls and tool results do not match"}`,
			wantCode:  "tool_call_mismatch",
			wantCalls: 1,
		},
		{
			name:      "11103 模型后端未启用",
			status:    400,
			body:      `{"code":11103,"msg":"Backend [deepseek-v4] is not supported"}`,
			wantCode:  "model_param_invalid",
			wantCalls: 1,
		},
		{
			name:      "11133 参数被模型拒绝（偶发同号重试一次）",
			status:    400,
			body:      `{"code":11133,"msg":"model_param_invalid: max_tokens below minimum"}`,
			wantCode:  "model_param_invalid",
			wantCalls: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 两个号：若发生轮转，上游会被打两次；阈值压到 1 用于探查连败喂入。
			p := testPoolWith(
				&auth.Auth{UID: "u1", AccessToken: "t1", ExpiresAt: 9999999999},
				&auth.Auth{UID: "u2", AccessToken: "t2", ExpiresAt: 9999999999},
			)
			p.SetDegrade(1, time.Hour, time.Hour)
			calls := 0
			var auths []string
			up := newFakeUpstream(t, func(authz string) (int, string, bool) {
				calls++
				auths = append(auths, authz)
				return tc.status, tc.body, false
			})
			h := NewHandler(Config{Pool: p, Upstream: up, SoftCooldown: time.Minute})

			rec := httptest.NewRecorder()
			body := `{"model":"cn:m","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"}]}`
			h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))

			if rec.Code != 400 {
				t.Fatalf("状态码 = %d，确定性请求错误必须回 400 而不是 503；body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), fmt.Sprintf(`"code":"%s"`, tc.wantCode)) {
				t.Fatalf("期望 error.code=%q；body=%s", tc.wantCode, rec.Body.String())
			}
			if calls != tc.wantCalls {
				t.Fatalf("上游被调用 %d 次，期望 %d 次（11133 只同号重试一次，不轮转）", calls, tc.wantCalls)
			}
			if tc.wantCalls == 2 && (len(auths) != 2 || auths[0] != auths[1]) {
				t.Fatalf("11133 重试必须同号，实际 auths=%v", auths)
			}
			// 不罚号：连败阈值已压到 1，喂过 NoteFailures 就会选不出来。
			if got := p.Pick(); got == nil {
				t.Fatal("账号被降权出池：请求级错误不该喂连败计数")
			}
		})
	}
}

// TestChatModelParamInvalidRetryOnceRecovers 11133 偶发：第一次被模型供应商拒绝，
// 隔一会儿同号重放成功——回 200 正常流，不换号、不罚号，且仍保住账号级前缀缓存。
func TestChatModelParamInvalidRetryOnceRecovers(t *testing.T) {
	var calls int
	var auths []string
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		auths = append(auths, authz)
		if calls == 1 {
			return 400, `{"code":11133,"msg":"the request parameters were rejected by the model provider"}`, false
		}
		return 200, sseOK, true
	})
	p := testPoolWith(
		&auth.Auth{UID: "bad", AccessToken: "at-bad", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	p.SetCredits("bad", 2000, 0)
	p.SetCredits("good", 1000, 0)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s（11133 偶发同号重试应成功）", rec.Code, rec.Body.String())
	}
	if calls != 2 {
		t.Fatalf("上游调用=%d want 2（原请求 + 一次同号重试）", calls)
	}
	if len(auths) != 2 || auths[0] != auths[1] {
		t.Fatalf("重试必须同号：%v", auths)
	}
	if !strings.Contains(rec.Body.String(), "你好") {
		t.Errorf("body 缺正常内容：%s", rec.Body.String())
	}
	for _, uid := range []string{"bad", "good"} {
		st, _ := p.Status(uid)
		if st.Cooling || st.Disabled || st.ErrTotal != 0 || st.BreakerFails != 0 || st.ConsecutiveFails != 0 || !st.DegradeUntil.IsZero() {
			t.Errorf("%s: 11133 重试不得罚号: %+v", uid, st)
		}
	}
}
