package upstream

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 余额聚合只统计积分包：资源点包（CapacityUnit=point，如 Buddy AI 体验版 15000 点）
// 与积分包同列在 Accounts 里，但属于另一套余额，不得计入积分余额、到期桶与包数。
// 两条路径（CreditPackages 逐包明细 / UserResourceSnapshot 首页快照）必须同口径过滤。
func TestCreditPackagesSkipsPointPackages(t *testing.T) {
	end := time.Now().In(softRateResetLoc).Add(7 * 24 * time.Hour).Truncate(time.Second)
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/v2/billing/meter/get-user-resource") {
			return nil, errors.New("wrong path: " + r.URL.Path)
		}
		return jsonResp(200, `{"code":0,"data":{"Response":{"Data":{"Accounts":[`+
			`{"PackageName":"credit","CycleCapacitySize":500,"CycleCapacityRemain":124,"CycleCapacityUsed":376,"CycleEndTime":"`+
			end.Format(packageEndLayout)+`","CapacityUnit":"credits"},`+
			`{"PackageName":"体验版资源点","CycleCapacitySize":15000,"CycleCapacityRemain":15000,"CycleCapacityUsed":0,"CycleEndTime":"`+
			end.Format(packageEndLayout)+`","CapacityUnit":"point"}`+
			`]}}}}`), nil
	})
	packs, remain, size, err := c.CreditPackages(&auth.Auth{AccessToken: "at", UID: "u1"})
	if err != nil {
		t.Fatalf("packages: %v", err)
	}
	if remain != 124 || size != 500 {
		t.Fatalf("remain/size=%d/%d want 124/500（point 包不得计入）", remain, size)
	}
	if len(packs) != 1 || packs[0].Name != "credit" {
		t.Fatalf("packs=%+v want 只有 credit 一条（point 包不得出现在明细里）", packs)
	}
}

func TestUserResourceSnapshotSkipsPointPackages(t *testing.T) {
	now := time.Now().In(softRateResetLoc)
	soon := now.Add(24 * time.Hour).Truncate(time.Second)
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/v2/billing/meter/get-user-resource") {
			return nil, errors.New("wrong path: " + r.URL.Path)
		}
		return jsonResp(200, `{"code":0,"data":{"Response":{"Data":{"Accounts":[`+
			`{"PackageName":"credit","CycleCapacitySize":500,"CycleCapacityRemain":124,"CycleCapacityUsed":376,"CycleEndTime":"`+
			soon.Format(packageEndLayout)+`","CapacityUnit":"credits"},`+
			`{"PackageName":"体验版资源点","CycleCapacitySize":15000,"CycleCapacityRemain":15000,"CycleCapacityUsed":0,"CycleEndTime":"`+
			soon.Format(packageEndLayout)+`","CapacityUnit":"point"}`+
			`]}}}}`), nil
	})
	remain, total, expiring, _, earliestRemaining, buckets, err := c.UserResourceSnapshot(
		&auth.Auth{AccessToken: "at", UID: "u1"}, 48*time.Hour,
	)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if remain != 124 || total != 500 || expiring != 124 {
		t.Fatalf("remain/total/expiring=%d/%d/%d want 124/500/124（point 包不得计入）", remain, total, expiring)
	}
	if earliestRemaining != 124 {
		t.Fatalf("earliestRemaining=%d want 124", earliestRemaining)
	}
	if len(buckets) != 1 || buckets[0].Remain != 124 {
		t.Fatalf("buckets=%+v want 单个 124 的积分桶（明细里的 point 包也不得进到期桶）", buckets)
	}
}
