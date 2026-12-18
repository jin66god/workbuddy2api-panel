package upstream

import (
	"strings"
	"testing"
)

// TestHardCreditHintRealmNeutral 断言额度耗尽提示不再承诺「等签到恢复」，
// 且不再声称国际版只能充值（两域签到活动均已开放，均可经下次签到回血）。
func TestHardCreditHintRealmNeutral(t *testing.T) {
	got := GatewayHint(ErrHardCredit, "hard credit limit reached", HintContext{})
	if strings.Contains(got, "waiting for daily check-in") {
		t.Fatalf("hint 仍在承诺等签到恢复: %q", got)
	}
	if strings.Contains(got, "global accounts need a top-up") {
		t.Fatalf("hint 仍声称国际版只能充值: %q", got)
	}
	if !strings.Contains(got, "daily check-in") || !strings.Contains(got, "top up") {
		t.Fatalf("hint 未给出签到回血/充值两条恢复路径: %q", got)
	}
}
