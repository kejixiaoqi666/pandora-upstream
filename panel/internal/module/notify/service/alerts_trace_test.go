package service

import "testing"

func TestTraceOf(t *testing.T) {
	for in, want := range map[string]string{
		"account=0190F0F0-0000-7000-8000-000000000001": "account=0190f0f0-0000-7000-8000-000000000001",
		"ip=203.0.113.9":         "ip=203.0.113.9",
		"ip=::ffff:203.0.113.9":  "ip=203.0.113.9",
		"ip=2001:db8::1":         "ip=2001:db8::1",
		"":                       "",
		"account=not-a-uuid":     "",
		"ip=javascript:alert(1)": "",
		"q=abc":                  "",
		"account=0190f0f0-0000-7000-8000-000000000001&ip=1.2.3.4": "",
	} {
		if got := traceOf(in); got != want {
			t.Fatalf("%q → %q，应为 %q", in, got, want)
		}
	}
}
