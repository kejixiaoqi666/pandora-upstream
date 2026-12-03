package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

func TestParseDNSProviders(t *testing.T) {
	providers, known := parseDNSProviders([]string{FeatureUsersDelta, "dns:cloudflare"})
	if known || providers != nil {
		t.Fatalf("没有清单标记的旧版节点端清单应未知，得 %v %v", providers, known)
	}

	providers, known = parseDNSProviders([]string{FeatureUsersDelta, featureDNSProviders, "dns:cloudflare", "dns:alidns", "dns:"})
	if !known || len(providers) != 2 || !providers["cloudflare"] || !providers["alidns"] {
		t.Fatalf("清单 = %v known=%v", providers, known)
	}

	providers, known = parseDNSProviders([]string{featureDNSProviders})
	if !known || len(providers) != 0 {
		t.Fatalf("只有标记没有项：清单已知且为空，得 %v %v", providers, known)
	}
}

func TestDNSProviderSupported(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	legacy := newSession(context.Background(), m, uuid.New(), "s1", Hello{Features: []string{FeatureUsersDelta}})
	if !legacy.DNSProviderSupported("route53") {
		t.Fatal("旧版节点端清单未知，应交给节点端自己判断（按支持处理）")
	}
	slim := newSession(context.Background(), m, uuid.New(), "s2", Hello{Features: []string{featureDNSProviders, "dns:cloudflare"}})
	if !slim.DNSProviderSupported("cloudflare") || slim.DNSProviderSupported("route53") {
		t.Fatal("清单已知时只认清单里的")
	}
}

func sessionDNSDoc(nodeID uuid.UUID, tag byte, challenge, provider string) NodeConfigDoc {
	d := mkDoc(nodeID, tag)
	d.JSON = []byte(`{"cert_challenge":"` + challenge + `","dns_provider":"` + provider + `","dns_env":{"SECRET_TOKEN":"do-not-log"}}`)
	return d
}

func TestWarnUnsupportedDNSLogsOncePerConfig(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	s := newSession(context.Background(), m, uuid.New(), "s", Hello{Features: []string{featureDNSProviders, "dns:cloudflare"}})
	nodeA, nodeB, nodeC := uuid.New(), uuid.New(), uuid.New()

	core, logs := observer.New(zapcore.DebugLevel)
	ctx := plog.With(context.Background(), zap.New(core))

	docs := []NodeConfigDoc{
		sessionDNSDoc(nodeA, 'a', "dns", "route53"),        // 节点端不含：警告
		sessionDNSDoc(nodeB, 'b', "dns", "cloudflare"),     // 含：不警告
		sessionDNSDoc(nodeC, 'c', "http", "route53"),       // 不是 DNS-01：不警告
		{NodeID: uuid.New(), JSON: []byte(`{`)},            // 坏 JSON：略过，不 panic
		sessionDNSDoc(uuid.New(), 'd', "DNS", " Route53 "), // 大小写与空白：规整后仍是不含
	}
	s.warnUnsupportedDNS(ctx, docs)
	s.warnUnsupportedDNS(ctx, docs) // 同一份配置不重复警告

	warns := logs.FilterLevelExact(zapcore.WarnLevel).All()
	if len(warns) != 2 {
		t.Fatalf("应警告 2 次（route53 两份各一次），得 %d：%v", len(warns), warns)
	}
	for _, w := range warns {
		if w.ContextMap()["dns_provider"] != "route53" {
			t.Fatalf("警告里应带规整后的托管商名：%v", w.ContextMap())
		}
		for _, v := range w.ContextMap() {
			if s, ok := v.(string); ok && s == "do-not-log" {
				t.Fatal("日志里不许出现 dns_env 的凭据")
			}
		}
	}

	// 配置变了（摘要不同）要再警告一次。
	changed := sessionDNSDoc(nodeA, 'z', "dns", "route53")
	s.warnUnsupportedDNS(ctx, []NodeConfigDoc{changed})
	if got := len(logs.FilterLevelExact(zapcore.WarnLevel).All()); got != 3 {
		t.Fatalf("摘要变了应再警告一次，累计 3，得 %d", got)
	}
}

func TestWarnUnsupportedDNSSilentWhenListUnknown(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	s := newSession(context.Background(), m, uuid.New(), "s", Hello{Features: []string{FeatureUsersDelta}})
	core, logs := observer.New(zapcore.DebugLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	s.warnUnsupportedDNS(ctx, []NodeConfigDoc{sessionDNSDoc(uuid.New(), 'a', "dns", "route53")})
	if logs.Len() != 0 {
		t.Fatalf("旧版节点端清单未知，不该警告：%v", logs.All())
	}
}
