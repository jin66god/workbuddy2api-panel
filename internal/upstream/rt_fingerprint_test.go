package upstream

import "testing"

func TestRTFingerprint(t *testing.T) {
	a := rtFingerprint("rt-secret-token")
	if len(a) != 12 {
		t.Fatalf("rtFingerprint len=%d want 12 (%q)", len(a), a)
	}
	if rtFingerprint("rt-secret-token") != a {
		t.Fatal("fingerprint must be deterministic")
	}
	if rtFingerprint("rt-other-token") == a {
		t.Fatal("different tokens should have different fingerprints")
	}
	if rtFingerprint("  ") != "" {
		t.Fatal("empty token should have empty fingerprint")
	}
}
