package service

import (
	"compress/gzip"
	"os"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 真实数据过一遍策略展开：只在设了 IPINTEL_REAL_FILE（iptoasn 的 ip2asn-combined.tsv.gz）时跑。
// 用来确认「国内机房」策略实际展开出多少前缀，离 policyMaxPrefixes 上限还有多远，并把数字打印出来记进 RESEARCH.md。
func TestPolicyExpansionRealDataset(t *testing.T) {
	path := os.Getenv("IPINTEL_REAL_FILE")
	if path == "" {
		t.Skip("未设 IPINTEL_REAL_FILE")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tab, err := ipintel.ParseIP2ASN(zr, ipintel.DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	pre, complete := tab.Prefixes(matchCNDatacenter, nil, 1<<30)
	if !complete || len(pre) == 0 {
		t.Fatalf("展开应成功且非空：%d %v", len(pre), complete)
	}
	split := splitWide(pre)
	v6 := 0
	for _, p := range pre {
		if p.Addr().Is6() {
			v6++
		}
	}
	t.Logf("国内机房高把握：展开 %d 条（IPv4 %d、IPv6 %d），拆分后 %d 条；上限 %d", len(pre), len(pre)-v6, v6, len(split), policyMaxPrefixes)
	if len(split) > policyMaxPrefixes {
		t.Fatalf("真实数据展开后超过上限 %d，策略永远不会下发", policyMaxPrefixes)
	}
}
