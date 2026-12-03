package panel

import (
	"slices"
	"testing"
)

func TestDNSProviderFeatures(t *testing.T) {
	got := DNSProviderFeatures([]string{"route53", "cloudflare", "cloudflare", "alidns"})
	want := []string{"dns_providers_v1", "dns:alidns", "dns:cloudflare", "dns:route53"}
	if !slices.Equal(got, want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}

	// 清单为空时仍带标记：「清单已知且为空」与「旧版没有清单」要分得开。
	if got := DNSProviderFeatures(nil); !slices.Equal(got, []string{FeatureDNSProviders}) {
		t.Fatalf("空清单应只有标记，得 %v", got)
	}

	in := []string{"b", "a"}
	DNSProviderFeatures(in)
	if !slices.Equal(in, []string{"b", "a"}) {
		t.Fatalf("不许改动传入的切片：%v", in)
	}
}
