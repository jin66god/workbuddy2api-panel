package main

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/server"
)

func TestWiringRespectsAutoRealmSwitch(t *testing.T) {
	p := pool.New("")
	for _, a := range []*auth.Auth{
		{UID: "cn1", AccessToken: "at1", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		{UID: "gl1", AccessToken: "gt1", ExpiresAt: time.Now().Add(time.Hour).Unix(), Domain: "www.workbuddy.ai"},
	} {
		p.Add(a)
		p.SetCredits(a.UID, 1000, 0)
	}
	on := realmAwareAvailableForModel(p, true)("auto:m")
	if len(on) != 2 {
		t.Fatalf("开关开启时 auto: 粘性可用集应为两域合并池，got %v", on)
	}
	off := realmAwareAvailableForModel(p, false)("auto:m")
	if len(off) != 1 || off[0] != "cn1" {
		t.Fatalf("开关关闭时 auto: 应按 cn 裸名解析，可用集只含 cn 号，got %v", off)
	}
	if r, b := server.ResolveModelForSticky("auto:m", false); r != "cn" || b != "auto:m" {
		t.Fatalf("ResolveModelForSticky 关闭时应返回 (cn, auto:m)，got (%q,%q)", r, b)
	}
}

func TestRestartRequiredIncludesAutoRealm(t *testing.T) {
	fields := restartRequiredFields(&Config{})
	found := false
	for _, f := range fields {
		if f == "auto_realm.enabled" {
			found = true
		}
	}
	if !found {
		t.Fatal("restartRequiredFields 应包含 auto_realm.enabled")
	}
}
