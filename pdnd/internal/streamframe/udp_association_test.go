package streamframe

import (
	"testing"

	M "github.com/sagernet/sing/common/metadata"
)

func TestUDPAssociationDestination(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dest  M.Socksaddr
		valid bool
	}{
		{"empty", M.Socksaddr{}, true},
		{"ipv4-unspecified", M.ParseSocksaddr("0.0.0.0:0"), true},
		{"ipv6-unspecified", M.ParseSocksaddr("[::]:0"), true},
		{"ipv4", M.ParseSocksaddr("192.0.2.1:53"), true},
		{"domain", M.ParseSocksaddr("example.test:53"), true},
		{"domain-zero", M.ParseSocksaddr("example.test:0"), false},
		{"ip-zero", M.ParseSocksaddr("192.0.2.1:0"), false},
		{"wildcard-port", M.ParseSocksaddr("0.0.0.0:53"), false},
		{"missing-address", M.Socksaddr{Port: 53}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest, err := UDPAssociationDestination(tc.dest)
			if (err == nil) != tc.valid {
				t.Fatalf("关联校验=%v", err)
			}
			if tc.valid && (!dest.IsValid() || dest.Port == 0 && !dest.Addr.IsUnspecified()) {
				t.Fatal("未规范化为可编码的多目标关联或有效目标")
			}
		})
	}
}
