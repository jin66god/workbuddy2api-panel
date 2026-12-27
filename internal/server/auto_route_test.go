package server

import "testing"

func TestResolveModelAuto(t *testing.T) {
	cases := []struct {
		in        string
		wantRealm string
		wantBare  string
		wantAuto  bool
	}{
		{"cn:deepseek-v4.1-flash", "cn", "deepseek-v4.1-flash", false},
		{"global:deepseek-v4.1-flash", "global", "deepseek-v4.1-flash", false},
		{"auto:deepseek-v4.1-flash", "", "deepseek-v4.1-flash", true},
		{"deepseek-v4.1-flash", "cn", "deepseek-v4.1-flash", false},
		{"Auto:deepseek-v4.1-flash", "cn", "Auto:deepseek-v4.1-flash", false},
		{"other:deepseek", "cn", "other:deepseek", false},
		{"", "cn", "", false},
	}
	for _, c := range cases {
		r, b, a := resolveModelEx(c.in)
		if r != c.wantRealm || b != c.wantBare || a != c.wantAuto {
			t.Errorf("resolveModelEx(%q) = (%q,%q,%v), want (%q,%q,%v)", c.in, r, b, a, c.wantRealm, c.wantBare, c.wantAuto)
		}
		// resolveModel 对 auto 返回空 realm（由调用方再选域），其余与 resolveModelEx 一致。
		r2, b2 := resolveModel(c.in)
		if r2 != c.wantRealm || b2 != c.wantBare {
			t.Errorf("resolveModel(%q) = (%q,%q), want (%q,%q)", c.in, r2, b2, c.wantRealm, c.wantBare)
		}
	}
}

func TestDecideAutoRealm(t *testing.T) {
	cases := []struct {
		name             string
		cnAvail, glAvail bool
		cnRate, glRate   string
		want             string
	}{
		{"both, global free", true, true, "0.11", "0", "global"},
		{"both, cn cheaper", true, true, "0.11", "0.29", "cn"},
		{"both, equal -> cn", true, true, "0.11", "0.11", "cn"},
		{"both, global unknown -> cn", true, true, "0.11", "", "cn"},
		{"both, cn unknown -> cn", true, true, "", "0", "cn"},
		{"both, both unknown -> cn", true, true, "", "", "cn"},
		{"global only", false, true, "0.11", "0", "global"},
		{"cn only", true, false, "0.11", "0", "cn"},
		{"none -> cn (error path)", false, false, "", "", "cn"},
	}
	for _, c := range cases {
		if got := decideAutoRealm(c.cnAvail, c.glAvail, c.cnRate, c.glRate); got != c.want {
			t.Errorf("%s: decideAutoRealm(%v,%v,%q,%q)=%q want %q", c.name, c.cnAvail, c.glAvail, c.cnRate, c.glRate, got, c.want)
		}
	}
}

func TestParseRateValue(t *testing.T) {
	for _, in := range []string{"0", "0.11", " 1.62 "} {
		if _, ok := parseRateValue(in); !ok {
			t.Errorf("parseRateValue(%q) should parse", in)
		}
	}
	for _, in := range []string{"", "x0.11", "n/a"} {
		if _, ok := parseRateValue(in); ok {
			t.Errorf("parseRateValue(%q) should not parse", in)
		}
	}
}
