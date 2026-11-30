package config

import "testing"

func TestValidDNSBackup(t *testing.T) {
	for raw, want := range map[string]bool{
		"udp://192.0.2.7:4003":  true,
		"tcp://192.0.2.7:4003":  true,
		"udp://dns.example:53":  true,
		"https://192.0.2.7:443": false,
		"udp://192.0.2.7":       false,
		"udp://192.0.2.7:0":     false,
		"udp://192.0.2.7:70000": false,
		"udp://u@192.0.2.7:53":  false,
		"udp://192.0.2.7:53/x":  false,
		"udp://:53":             false,
		"":                      false,
	} {
		if got := validDNSBackup(raw); got != want {
			t.Errorf("validDNSBackup(%q) = %v, 期望 %v", raw, got, want)
		}
	}
}
