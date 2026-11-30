package wire

import (
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/testpki"
)

func TestCertSourceReissuesWhenExtraHostsChange(t *testing.T) {
	now := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	extra := []string{}
	cs := &CertSource{ca: testpki.New(t), host: "node.example.test", extra: func() []string { return extra }, now: func() time.Time { return now }, log: zap.NewNop()}
	first, err := cs.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cs.sans != "node.example.test" {
		t.Fatalf("证书主机：%q", cs.sans)
	}
	extra = []string{"link.example.test", "node.example.test"}
	second, err := cs.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || cs.sans != "node.example.test,link.example.test" {
		t.Fatalf("通信域名变了应当重签：%q", cs.sans)
	}
	if len(second.Leaf.DNSNames) != 2 {
		t.Fatalf("SAN 应含两个主机：%v", second.Leaf.DNSNames)
	}
}
