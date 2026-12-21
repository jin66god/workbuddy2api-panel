package main

import (
	"testing"
	"time"
)

// TestTaskPacingDefaultsAndValidation 任务时间打散四参数：默认值、关闭(0)、非法/负值报错。
func TestTaskPacingDefaultsAndValidation(t *testing.T) {
	c := Default()
	if err := c.normalize(); err != nil {
		t.Fatalf("default normalize: %v", err)
	}
	if c.TaskSlotJitterDur != 5*time.Minute || c.TaskKindStaggerDur != 10*time.Second ||
		c.TaskAccountDelayDur != 2*time.Second || c.TaskAccountJitterDur != 3*time.Second {
		t.Fatalf("defaults: %v %v %v %v", c.TaskSlotJitterDur, c.TaskKindStaggerDur, c.TaskAccountDelayDur, c.TaskAccountJitterDur)
	}
	for _, bad := range []string{"-1s", "notaduration"} {
		c2 := Default()
		c2.Schedule.TaskSlotJitter = bad
		if err := c2.normalize(); err == nil {
			t.Fatalf("invalid task_slot_jitter=%q should fail", bad)
		}
	}
	c3 := Default()
	c3.Schedule.TaskSlotJitter = "0"
	c3.Schedule.TaskKindStagger = ""
	c3.Schedule.TaskAccountDelay = "0"
	c3.Schedule.TaskAccountJitter = "0"
	if err := c3.normalize(); err != nil {
		t.Fatalf("zero/throttle-off normalize: %v", err)
	}
	if c3.TaskSlotJitterDur != 0 || c3.TaskKindStaggerDur != 10*time.Second || c3.TaskAccountDelayDur != 0 || c3.TaskAccountJitterDur != 0 {
		t.Fatalf("parsed: %v %v %v %v", c3.TaskSlotJitterDur, c3.TaskKindStaggerDur, c3.TaskAccountDelayDur, c3.TaskAccountJitterDur)
	}
}
