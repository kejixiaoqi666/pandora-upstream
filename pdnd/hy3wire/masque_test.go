package hy3wire

import (
	"net/http"
	"testing"
)

func TestIsMASQUERequest(t *testing.T) {
	path := "https://proxy.test/.well-known/masque/udp/1.1.1.1/53/"
	connectUDP, _ := http.NewRequest(http.MethodConnect, path, nil)
	connectUDP.Proto = ConnectUDPProtocol
	if !IsMASQUERequest(connectUDP) {
		t.Fatal("扩展 CONNECT + connect-udp 应判为 MASQUE")
	}
	// 只有路径前缀、没有 :protocol 的普通 CONNECT 不算（之前按前缀判太宽）。
	plain, _ := http.NewRequest(http.MethodConnect, path, nil)
	if IsMASQUERequest(plain) {
		t.Fatal("普通 CONNECT 不应判为 MASQUE")
	}
	get, _ := http.NewRequest(http.MethodGet, path, nil)
	get.Proto = ConnectUDPProtocol
	if IsMASQUERequest(get) {
		t.Fatal("GET 不应判为 MASQUE")
	}
	if IsMASQUERequest(nil) {
		t.Fatal("nil 不应判为 MASQUE")
	}
}

func TestParseMASQUETarget(t *testing.T) {
	for _, tc := range []struct {
		path     string
		wantHost string
		wantPort uint16
		wantErr  bool
	}{
		{"/.well-known/masque/udp/1.1.1.1/53/", "1.1.1.1", 53, false},
		{"/.well-known/masque/udp/dns.google/443", "dns.google", 443, false},
		{"/.well-known/masque/udp/2001%3Adb8%3A%3A1/853/", "2001:db8::1", 853, false},
		{"/.well-known/masque/udp/%5B2001%3Adb8%3A%3A1%5D/853/", "2001:db8::1", 853, false},
		{"/.well-known/masque/udp/a%2Fb/53/", "a/b", 53, false},
		{"/.well-known/masque/udp/host", "", 0, true},
		{"/.well-known/masque/udp/host/0/", "", 0, true},
		{"/.well-known/masque/udp/host/70000/", "", 0, true},
		{"/.well-known/masque/udp/host/53/extra/", "", 0, true},
		{"/.well-known/masque/udp//53/", "", 0, true},
		{"/wrong/prefix/1.1.1.1/53/", "", 0, true},
	} {
		got, err := ParseMASQUETarget(tc.path)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%q: err=%v wantErr=%v", tc.path, err, tc.wantErr)
		}
		if !tc.wantErr && (got.Host != tc.wantHost || got.Port != tc.wantPort) {
			t.Fatalf("%q: got %s:%d want %s:%d", tc.path, got.Host, got.Port, tc.wantHost, tc.wantPort)
		}
	}
}
