package scheduler

import (
	"math/rand/v2"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// shufflePoolList 每轮随机打乱后台任务的账号执行顺序（Fisher-Yates），避免大号池
// 每轮总按固定顺序请求上游。只打乱调用方独占的切片，不改账号池选号顺序。
func shufflePoolList(list []pool.Status) {
	if len(list) < 2 {
		return
	}
	rand.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
}

// shuffleStrings 同 shufflePoolList，用于 uid 列表（测活批次等）。
func shuffleStrings(items []string) {
	if len(items) < 2 {
		return
	}
	rand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
}
