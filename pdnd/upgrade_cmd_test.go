package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aegispanel/nodeagent/certs"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
)

func TestBuildSerialValue(t *testing.T) {
	old := buildSerial
	t.Cleanup(func() { buildSerial = old })
	for in, want := range map[string]uint64{"0": 0, "": 0, "dev": 0, "-1": 0, "1792540800": 1792540800, " 42 ": 42} {
		buildSerial = in
		if got := buildSerialValue(); got != want {
			t.Fatalf("buildSerial=%q → %d, want %d", in, got, want)
		}
	}
}

// 本地构建（未注入）必须是 0：dev 构建不声明 upgrade_v1、助手拒绝一切升级。
func TestBuildSerialDefaultsToDev(t *testing.T) {
	if buildSerial != "0" {
		t.Fatalf("buildSerial 缺省值 = %q，应为 \"0\"（由发布构建 -X 注入）", buildSerial)
	}
}

func testKeyring(t *testing.T) *upgrade.Keyring {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return keyringOf(t, pub)
}

// keyringOf 经生产的 upgrade.LoadKeyring 从内存文件系统装出公钥环（一把公钥一个 .pub 文件）。
func keyringOf(t *testing.T, pubs ...ed25519.PublicKey) *upgrade.Keyring {
	t.Helper()
	fsys := fstest.MapFS{}
	for i, pub := range pubs {
		fsys[fmt.Sprintf("k%d.pub", i)] = &fstest.MapFile{Data: []byte(base64.StdEncoding.EncodeToString(pub) + "\n")}
	}
	ring, err := upgrade.LoadKeyring(fsys, "*.pub")
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func TestUpgradeUnsupportedReasons(t *testing.T) {
	ok := upgradeEnv{serial: 100, keyring: testKeyring(t), exe: upgrade.DefaultBinPath}
	if why := ok.upgradeUnsupported(); why != "" {
		t.Fatalf("前提齐全时应支持，得 %q", why)
	}
	cases := map[string]func(e *upgradeEnv){
		"dev 构建":     func(e *upgradeEnv) { e.serial = 0 },
		"公钥加载失败":     func(e *upgradeEnv) { e.keyringErr = errors.New("bad pub") },
		"没有内置公钥":     func(e *upgradeEnv) { e.keyring = keyringOf(t) },
		"取不到二进制路径":   func(e *upgradeEnv) { e.exeErr = errors.New("no exe") },
		"二进制不在固定路径":  func(e *upgradeEnv) { e.exe = "/opt/pandora-native" },
		"没装 path 单元": func(e *upgradeEnv) { e.pathUnitErr = os.ErrNotExist },
	}
	for name, mutate := range cases {
		e := ok
		mutate(&e)
		if why := e.upgradeUnsupported(); why == "" {
			t.Fatalf("%s：应不支持在线升级", name)
		}
	}
}

func TestSessionFeaturesAdvertiseHy2Hop(t *testing.T) {
	if got := sessionFeatures(nil); !slices.Contains(got, "hy2_hop") {
		t.Fatalf("主面板与额外面板共用的能力清单缺 hy2_hop: %v", got)
	}
}

func TestNewUpgraderAndFeatures(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := loadTestConfig(t, `{"panel":{"address":"panel.example.test"},"upgrade":{"allow_http":true}}`)
	if !cfg.Upgrade.AllowHTTP {
		t.Fatal("upgrade.allow_http 应被解析")
	}

	// 不满足前提：返回接口零值（不是带类型的 nil 指针），Hello 只声明 users_delta。
	up := newUpgrader(cfg, upgradeEnv{}, "sha", nil, log)
	if up != nil {
		t.Fatalf("不支持时应返回 nil，得 %#v", up)
	}
	dnsFeatures := panel.DNSProviderFeatures(certs.DNSProviderNames())
	if got := sessionFeatures(up); !slices.Equal(got, append([]string{panel.FeatureUsersDelta, panel.FeatureCertACME, panel.FeatureDefense, panel.FeatureHy2Hop,
		panel.FeatureProtoHY3, panel.FeatureProtoFless, panel.FeatureProtoFraw, panel.FeatureFrawMedia, panel.FeatureSSUoT, panel.FeatureBandwidthLimit, panel.FeatureRuleSets,
		panel.FeatureOutboundGroup, panel.FeatureSendThrough, panel.FeatureListenIP, panel.FeatureAudit, panel.FeatureConnLimit, panel.FeatureSniff, panel.FeatureRealitySIDMark, panel.FeatureChainExternal, panel.FeatureOutboundProto}, dnsFeatures...)) {
		t.Fatalf("features = %v", got)
	}

	env := upgradeEnv{serial: 100, keyring: testKeyring(t), exe: upgrade.DefaultBinPath}
	up = newUpgrader(cfg, env, "abc", nil, log)
	agent, ok := up.(*upgrade.Agent)
	if !ok || agent == nil {
		t.Fatalf("支持时应返回 *upgrade.Agent，得 %#v", up)
	}
	if agent.Dir != upgrade.DefaultStateDir || agent.BuildSerial != 100 || agent.BinarySHA256 != "abc" || !agent.AllowHTTP {
		t.Fatalf("Agent 参数不对: %+v", agent)
	}
	if got := sessionFeatures(up); !slices.Equal(got, append([]string{panel.FeatureUsersDelta, panel.FeatureCertACME, panel.FeatureDefense, panel.FeatureHy2Hop,
		panel.FeatureProtoHY3, panel.FeatureProtoFless, panel.FeatureProtoFraw, panel.FeatureFrawMedia, panel.FeatureSSUoT, panel.FeatureBandwidthLimit, panel.FeatureRuleSets,
		panel.FeatureOutboundGroup, panel.FeatureSendThrough, panel.FeatureListenIP, panel.FeatureAudit, panel.FeatureConnLimit, panel.FeatureSniff, panel.FeatureRealitySIDMark, panel.FeatureChainExternal, panel.FeatureOutboundProto, panel.FeatureUpgrade, panel.FeatureRevert, panel.FeatureUpgradePreflight}, dnsFeatures...)) {
		t.Fatalf("features = %v", got)
	}
}

// Hello 里带本二进制能用的 DNS-01 托管商清单：标记在前，每家一项 dns:<正名>，与 DNSProviderNames 一一对应。
func TestSessionFeaturesAdvertiseDNSProviders(t *testing.T) {
	features := sessionFeatures(nil)
	if !slices.Contains(features, panel.FeatureDNSProviders) {
		t.Fatalf("Hello 应带清单标记 %q：%v", panel.FeatureDNSProviders, features)
	}
	var listed []string
	for _, f := range features {
		if name, ok := strings.CutPrefix(f, panel.DNSProviderPrefix); ok {
			listed = append(listed, name)
		}
	}
	if want := certs.DNSProviderNames(); !slices.Equal(listed, want) {
		t.Fatalf("清单 %v 应等于 DNSProviderNames %v", listed, want)
	}
	if len(listed) < 16 {
		t.Fatalf("清单至少应有瘦身构建的 16 家，得 %d", len(listed))
	}
}

func TestConfigUpgradeRejectsUnknownField(t *testing.T) {
	path := t.TempDir() + "/config.json"
	if err := os.WriteFile(path, []byte(`{"panel":{"address":"p.example.test"},"upgrade":{"url":"https://x.example.test"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("upgrade 段里的未知字段应报错")
	}
}

func TestUpgradeApplyRejectsArgsAndNonRoot(t *testing.T) {
	if err := upgradeApplyCommand([]string{"/tmp/evil"}, io.Discard); err == nil {
		t.Fatal("upgrade-apply 不应接受参数")
	}
	if os.Geteuid() == 0 {
		t.Skip("以 root 运行测试时跳过非 root 分支")
	}
	if err := upgradeApplyCommand(nil, io.Discard); err == nil {
		t.Fatal("非 root 运行 upgrade-apply 应报错")
	}
}
