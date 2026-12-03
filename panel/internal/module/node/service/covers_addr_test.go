package service

import "testing"

func TestCoverCheckAddress(t *testing.T) {
	good := map[string]string{
		"203.0.113.10":        "203.0.113.10",
		" 2001:DB8::10 ":      "2001:db8::10",
		"::ffff:203.0.113.10": "203.0.113.10",
		"Entry.Example.Test":  "entry.example.test",
		"a-b.c1.example.test": "a-b.c1.example.test",
	}
	for in, want := range good {
		got, err := coverCheckAddress(in)
		if err != nil || got != want {
			t.Errorf("coverCheckAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "nodots", "1.2.3", "203.0.113.256", "a..example.test", "-a.example.test", "under_score.example.test",
		"host.example.test.", "fe80::1%eth0", "示例.中国", "203.0.113.1:80", "1.2.3.4.5"} {
		if got, err := coverCheckAddress(bad); err == nil {
			t.Errorf("coverCheckAddress(%q) = %q, 应被拒", bad, got)
		}
	}
}
