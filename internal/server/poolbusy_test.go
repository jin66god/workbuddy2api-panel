package server

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// TestOnlyInFlightFull 全池在途占满的判据：只有「号都健康、只是跑满了在途名额」才算，
// 混入冷却/暂停/禁用/保底任何一项都要回落到原来的 503 no_healthy_account。
func TestOnlyInFlightFull(t *testing.T) {
	cases := []struct {
		name string
		why  pool.NoPick
		want bool
	}{
		{"全池在途占满", pool.NoPick{Total: 3, InFlightFull: 3}, true},
		{"有在途也有健康号", pool.NoPick{Total: 3, InFlightFull: 2, Healthy: 1}, false},
		{"在途+冷却", pool.NoPick{Total: 3, InFlightFull: 2, Cooling: 1}, false},
		{"在途+暂停", pool.NoPick{Total: 3, InFlightFull: 2, Paused: 1}, false},
		{"在途+禁用", pool.NoPick{Total: 3, InFlightFull: 2, Disabled: 1}, false},
		{"在途+积分保底", pool.NoPick{Total: 3, InFlightFull: 2, Floor: 1}, false},
		{"空池", pool.NoPick{}, false},
	}
	for _, c := range cases {
		if got := onlyInFlightFull(c.why); got != c.want {
			t.Errorf("%s: onlyInFlightFull=%v want %v (%s)", c.name, got, c.want, c.why.String())
		}
	}
	if poolBusyRetryAfterSec <= 0 {
		t.Fatalf("poolBusyRetryAfterSec=%d，Retry-After 必须是正数", poolBusyRetryAfterSec)
	}
}
