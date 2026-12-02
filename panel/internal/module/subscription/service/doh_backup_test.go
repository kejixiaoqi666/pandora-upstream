package service

import (
	"reflect"
	"testing"
)

func TestDoHBackupURLsFor(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	got := dohBackupURLsFor([]string{"https://b1.example.net", "https://b2.example.net:8443"}, "0123456789ab", "tok0123456789abcdef", covers)
	want := []string{
		"https://b1.example.net/0123456789ab/tok0123456789abcdef/dns-query",
		"https://b2.example.net:8443/0123456789ab/tok0123456789abcdef/dns-query",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("备用 DoH 地址 = %v, 期望 %v", got, want)
	}
	if dohBackupURLsFor([]string{"https://b1.example.net"}, "p", "t", nil) != nil || dohBackupURLsFor(nil, "p", "t", covers) != nil {
		t.Fatal("没有伪装域名或没有备用时应为空")
	}
	if dnsBackupsFor([]string{"udp://192.0.2.7:4003"}, nil) != nil || len(dnsBackupsFor([]string{"udp://192.0.2.7:4003"}, covers)) != 1 {
		t.Fatal("明文备用只在有伪装域名时给出")
	}
}
