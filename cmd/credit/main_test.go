package main

import "testing"

// 资源点包（CapacityUnit=point，如 Buddy AI 体验版 15000 点）不计入积分合计与包数；
// 积分包（credits / 空串旧口径）照常聚合。
func TestSumResourcePackagesSkipsPointPackages(t *testing.T) {
	accts := []resourcePackage{
		{CapacitySize: 500, CapacityRemain: 124, CycleCapacitySize: 500, CycleCapacityRemain: 124, CapacityUnit: "credits"},
		{CapacitySize: 15000, CapacityRemain: 15000, CycleCapacitySize: 15000, CycleCapacityRemain: 15000, CapacityUnit: "point"},
		{CapacitySize: 80, CapacityRemain: 50, CapacityUnit: "Credit"},
		{CapacitySize: 30, CapacityRemain: 30, CapacityUnit: ""},
	}
	remain, _, size, packs := sumResourcePackages(accts)
	if remain != 124+50+30 {
		t.Fatalf("remain=%d want %d（point 包不得计入）", remain, 124+50+30)
	}
	if size != 500+80+30 {
		t.Fatalf("size=%d want %d（point 包不得计入）", size, 500+80+30)
	}
	if packs != 3 {
		t.Fatalf("packs=%d want 3（只计积分包）", packs)
	}
}
