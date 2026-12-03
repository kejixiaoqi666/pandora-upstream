package certs

import (
	"reflect"
	"sort"
	"testing"

	"github.com/aegispanel/nodeapi/protocols"
)

// 面板放行的 DNS-01 托管商（nodeapi/protocols 的描述文件）节点端都得认，反之亦然。
func TestDNSProvidersMatchDescriptor(t *testing.T) {
	var have []string
	for name := range dnsProviders {
		have = append(have, name)
	}
	sort.Strings(have)
	if want := protocols.DNSProviderNames(); !reflect.DeepEqual(have, want) {
		t.Fatalf("节点端托管商 %v 与描述文件 %v 不一致", have, want)
	}
}
