package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
	"github.com/aegispanel/nodeagent/v6core"
)

func TestV6SessionFeaturesExact(t *testing.T) {
	want := []string{panel.FeatureUsersDelta, panel.FeatureCertACME, panel.FeatureHy2Hop, panel.FeatureProtoHY3, panel.FeatureProtoFless, panel.FeatureProtoFraw, panel.FeatureListenIP, panel.FeatureDefense}
	if got := v6SessionFeatures(nil); !slices.Equal(got, want) {
		t.Fatalf("features=%v", got)
	}
	for _, unsupported := range []string{panel.FeatureFrawMedia, panel.FeatureBandwidthLimit, panel.FeatureConnLimit, panel.FeatureSniff, panel.FeatureRuleSets, panel.FeatureOutboundGroup, panel.FeatureUpgrade} {
		if slices.Contains(v6SessionFeatures(nil), unsupported) {
			t.Fatalf("unsupported feature advertised: %s", unsupported)
		}
	}
}

func TestV6WorkersConfigAndOptions(t *testing.T) {
	writeCfg := func(body string) string {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// 合法配置值校验
	for _, body := range []string{
		`{"panel":{"address":"panel.example.test:9443"}}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"auto","v6_pin_workers":true}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"1","v6_pin_workers":false}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"4"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"64"}`,
	} {
		if _, err := loadConfig(writeCfg(body)); err != nil {
			t.Fatalf("valid config rejected (%s): %v", body, err)
		}
	}

	// 非法配置值必须拒绝
	for _, body := range []string{
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"0"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"65"}`,
		`{"panel":{"address":"panel.example.test:9443"},"v6_workers":"bad"}`,
	} {
		if _, err := loadConfig(writeCfg(body)); err == nil {
			t.Fatalf("invalid config accepted: %s", body)
		}
	}

	// buildV6EngineOptions 优先级：CLI > ENV > config
	log := slog.New(slog.DiscardHandler)
	bTrue, bFalse := true, false
	cfg := &config{V6Workers: "4", V6PinWorkers: &bFalse}

	t.Run("default_empty", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		opts, err := buildV6EngineOptions(&config{}, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "" || opts.PinWorkersSet {
			t.Fatalf("unexpected default opts: %+v", opts)
		}
	})
	t.Run("config_only", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		opts, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "4" || !opts.PinWorkersSet || opts.PinWorkers {
			t.Fatalf("unexpected config opts: %+v", opts)
		}
	})
	t.Run("env_overrides_config", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "auto")
		t.Setenv(v6core.EnvV6PinWorkers, "true")
		opts, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "auto" || !opts.PinWorkersSet || !opts.PinWorkers {
			t.Fatalf("unexpected env opts: %+v", opts)
		}
	})
	t.Run("cli_overrides_env_and_config", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "auto")
		t.Setenv(v6core.EnvV6PinWorkers, "true")
		opts, err := buildV6EngineOptions(&config{V6Workers: "2", V6PinWorkers: &bTrue}, "/bin/rn_server_bin", log, "3", &bFalse)
		if err != nil {
			t.Fatal(err)
		}
		if opts.Workers != "3" || !opts.PinWorkersSet || opts.PinWorkers {
			t.Fatalf("unexpected cli opts: %+v", opts)
		}
	})
	t.Run("invalid_env_rejected", func(t *testing.T) {
		t.Setenv(v6core.EnvV6Workers, "65")
		t.Setenv(v6core.EnvV6PinWorkers, "")
		if _, err := buildV6EngineOptions(cfg, "/bin/rn_server_bin", log, "", nil); err == nil {
			t.Fatal("expected invalid env workers error")
		}
	})
}

type fakeDrainerCore struct {
	core.Core
	drained map[string][]core.UserTraffic
}

func (f fakeDrainerCore) CloseAndDrainTraffic() (map[string][]core.UserTraffic, error) {
	return f.drained, nil
}

func TestShutdownTenantsPersistsDrainWhenLoopHangs(t *testing.T) {
	drainDir := filepath.Join(t.TempDir(), "drain")
	never := make(chan struct{})
	kernel := fakeDrainerCore{
		drained: map[string][]core.UserTraffic{
			"node-1": {{ID: 7, Upload: 111, Download: 222}},
		},
	}
	shutdownTenants(slog.New(slog.DiscardHandler), kernel, []shutdownTarget{
		{name: "p1", loopDone: never, drainDir: drainDir},
	})
	entries, err := os.ReadDir(drainDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected persisted drain batch in %s, entries=%v err=%v", drainDir, entries, err)
	}
}

type recordingKernel struct {
	core.Core
	applied int
}

func (k *recordingKernel) ApplyInbound(*core.InboundConfig, *core.Routing) error {
	k.applied++
	return nil
}

func (k *recordingKernel) ApplyInboundWithUsers(*core.InboundConfig, *core.Routing, []core.User) error {
	k.applied++
	return nil
}

func writeTestIdentityDir(t *testing.T, serverID string) string {
	t.Helper()
	dir := t.TempDir()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spiffe, _ := url.Parse("spiffe://pandora/server/" + serverID)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "node"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs: []*url.URL{spiffe},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("server_id", []byte(serverID))
	mustWrite("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	mustWrite("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))
	mustWrite("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyDER}))
	return dir
}

func seedCachedNode(t *testing.T, stateDir, serverID, nodeID string) {
	t.Helper()
	nodesDir := filepath.Join(stateDir, "nodes")
	nodeDir := filepath.Join(nodesDir, nodeID)
	if err := os.MkdirAll(nodeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgJSON := []byte(`{"listen_port":12345}`)
	sum := sha256.Sum256(cfgJSON)
	srvBytes, _ := json.Marshal(map[string]any{"format": 2, "server_id": serverID, "nodes": []string{nodeID}, "saved_at": time.Now().UTC()})
	cfgBytes, _ := json.Marshal(map[string]any{"format": 2, "node_id": nodeID, "node_type": "vless", "content_sha256": hex.EncodeToString(sum[:]), "config_json": cfgJSON, "saved_at": time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(nodesDir, "server.json"), srvBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "config.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInitV6TenantDoesNotStartCacheOnSessionFailure(t *testing.T) {
	const serverID = "00000000-0000-4000-8000-000000000099"
	idDir := writeTestIdentityDir(t, serverID)
	id, err := panel.LoadIdentity(idDir)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	seedCachedNode(t, stateDir, serverID, "cached-node-1")

	kernel := &recordingKernel{}
	ten := &tenant{
		spec:     panelSpec{Name: "p1", StateDir: stateDir, IdentityDir: idDir, Address: "panel.example.test:9443"},
		identity: id,
		log:      slog.New(slog.DiscardHandler),
	}
	wantErr := errors.New("session boom")
	if _, err := initV6Tenant(ten, kernel, "sha", nil, nil, func(panel.SessionOptions) (*panel.Session, error) {
		return nil, wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("expected session error, got %v", err)
	}
	if kernel.applied != 0 {
		t.Fatalf("cached inbound started despite session failure: applied=%d", kernel.applied)
	}
}

func TestResolveV6BinPrecedenceAndDropInTemplate(t *testing.T) {
	t.Run("default_empty_uses_native_go", func(t *testing.T) {
		t.Setenv(EnvV6Bin, "")
		if got := resolveV6Bin(""); got != "" {
			t.Fatalf("got=%q want empty", got)
		}
	})
	t.Run("env_enables_v6_canary", func(t *testing.T) {
		t.Setenv(EnvV6Bin, "  /usr/local/bin/rn_server_bin  ")
		if got := resolveV6Bin(""); got != "/usr/local/bin/rn_server_bin" {
			t.Fatalf("got=%q", got)
		}
	})
	t.Run("cli_overrides_env", func(t *testing.T) {
		t.Setenv(EnvV6Bin, "/usr/local/bin/rn_server_bin")
		if got := resolveV6Bin("/opt/custom/rn_server_bin"); got != "/opt/custom/rn_server_bin" {
			t.Fatalf("got=%q", got)
		}
	})
	t.Run("dropin_template_keeps_hardening_intact", func(t *testing.T) {
		raw, err := os.ReadFile("release/pandora-native-v6.conf.example")
		if err != nil {
			t.Fatalf("read drop-in template: %v", err)
		}
		text := string(raw)
		if !strings.Contains(text, "EnvironmentFile=-/etc/pandora-native/v6.env") {
			t.Fatalf("drop-in missing optional EnvironmentFile: %s", text)
		}
		for _, forbidden := range []string{"ProtectSystem=false", "NoNewPrivileges=false", "MemoryDenyWriteExecute=false", "User=root"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("drop-in weakens hardening: %s", forbidden)
			}
		}
	})
}

func TestV6SessionFeaturesUpgradeCapabilities(t *testing.T) {
	features := v6SessionFeatures(&upgrade.Agent{})
	for _, want := range []string{panel.FeatureUpgrade, panel.FeatureRevert, panel.FeatureUpgradePreflight} {
		if !slices.Contains(features, want) {
			t.Fatalf("missing %s in %v", want, features)
		}
	}
}

func TestV6ProcessHealthHelloFiltersOldExits(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	state := processState{Started: now.Unix(), Exits: []int64{now.Add(-25 * time.Hour).Unix(), now.Add(-time.Hour).Unix()}, LastAt: now.Add(-time.Hour).Unix(), LastReason: exitKilled, LastDetail: "old detail"}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	got := (v6ProcessHealth{path: filepath.Join(dir, "state.json")}).Hello()
	if got.UncleanExits_24H != 1 || got.LastExitUnix != state.LastAt || got.LastExitReason != exitKilled || got.LastExitDetail != state.LastDetail {
		t.Fatalf("health=%#v", got)
	}
}
