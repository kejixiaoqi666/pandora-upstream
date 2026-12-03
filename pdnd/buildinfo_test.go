package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/certs"
)

func TestBuildInfoReportsFlavorAndProviders(t *testing.T) {
	old := buildVersion
	t.Cleanup(func() { buildVersion = old })
	buildVersion = "2026.10.30-test"

	var out bytes.Buffer
	if err := printBuildInfo(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("应是单行 JSON：%q", out.String())
	}
	var got buildInfo
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("输出不是 JSON：%v\n%s", err, out.String())
	}
	if got.Version != "2026.10.30-test" {
		t.Fatalf("version = %q", got.Version)
	}
	if !slices.Equal(got.DNSProviders, certs.DNSProviderNames()) {
		t.Fatalf("dns_providers = %v，应等于 DNSProviderNames %v", got.DNSProviders, certs.DNSProviderNames())
	}
	if len(got.DNSProviders) != 16 || slices.Contains(got.DNSProviders, "route53") {
		t.Fatalf("托管商应是 16 家且不含 route53：%v", got.DNSProviders)
	}
}
