package v6core

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTranslateTsubasaValidProfiles(t *testing.T) {
	baseCfg := func(raw map[string]any) *core.InboundConfig {
		return &core.InboundConfig{
			Tag:      "tsubasa-in",
			Protocol: "tsubasa",
			Listen:   "198.51.100.10",
			Port:     8443,
			Raw:      raw,
		}
	}

	minimal, err := TranslateInbound(baseCfg(map[string]any{}), nil)
	if err != nil {
		t.Fatalf("minimal translate failed: %v", err)
	}
	if minimal.Protocol != "tsubasa" || minimal.UsersProto != UsersProtoTsubasa || minimal.NeedsTLS || minimal.Network != "udp" {
		t.Fatalf("unexpected minimal spec: %+v", minimal)
	}
	wantMinimal := []string{"--proto", "tsubasa", "--listen", "198.51.100.10:8443", "--allow-non-loopback"}
	if !slices.Equal(minimal.Args, wantMinimal) {
		t.Fatalf("minimal args=%v want %v", minimal.Args, wantMinimal)
	}
	for _, forbidden := range []string{"--tsubasa-upstream", "--tsubasa-obfs", "--tsubasa-fec", "--dns"} {
		if slices.Contains(minimal.Args, forbidden) {
			t.Fatalf("minimal args unexpectedly contained %s: %v", forbidden, minimal.Args)
		}
	}

	full, err := TranslateInbound(baseCfg(map[string]any{
		"network":  "UDP",
		"obfs":     "TLS",
		"fec":      true,
		"upstream": "198.51.100.20:19502",
		"dns":      "1.1.1.1:53",
	}), nil)
	if err != nil {
		t.Fatalf("full translate failed: %v", err)
	}
	wantFull := []string{
		"--proto", "tsubasa",
		"--listen", "198.51.100.10:8443",
		"--allow-non-loopback",
		"--tsubasa-upstream", "198.51.100.20:19502",
		"--tsubasa-obfs", "tls",
		"--tsubasa-fec",
		"--dns", "1.1.1.1:53",
	}
	if !slices.Equal(full.Args, wantFull) {
		t.Fatalf("full args=%v want %v", full.Args, wantFull)
	}

	noneObfs, err := TranslateInbound(baseCfg(map[string]any{
		"obfs":     " NoNe ",
		"fec":      false,
		"upstream": "",
		"dns":      "",
	}), nil)
	if err != nil {
		t.Fatalf("obfs none translate failed: %v", err)
	}
	wantNone := append(append([]string(nil), wantMinimal...), "--tsubasa-obfs", "none")
	if !slices.Equal(noneObfs.Args, wantNone) {
		t.Fatalf("none args=%v want %v", noneObfs.Args, wantNone)
	}

	plainObfs, err := TranslateInbound(baseCfg(map[string]any{
		"obfs": " PlAiN ",
		"fec":  false,
	}), nil)
	if err != nil {
		t.Fatalf("obfs plain translate failed: %v", err)
	}
	wantPlain := append(append([]string(nil), wantMinimal...), "--tsubasa-obfs", "plain")
	if !slices.Equal(plainObfs.Args, wantPlain) {
		t.Fatalf("plain args=%v want %v", plainObfs.Args, wantPlain)
	}

	ipv6DNS, err := TranslateInbound(baseCfg(map[string]any{
		"dns": "[2606:4700:4700::1111]:53",
	}), nil)
	if err != nil {
		t.Fatalf("ipv6 dns translate failed: %v", err)
	}
	wantIPv6 := append(append([]string(nil), wantMinimal...), "--dns", "[2606:4700:4700::1111]:53")
	if !slices.Equal(ipv6DNS.Args, wantIPv6) {
		t.Fatalf("ipv6 dns args=%v want %v", ipv6DNS.Args, wantIPv6)
	}

	withObfs, err := TranslateInbound(baseCfg(map[string]any{"obfs": "tls"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	withFEC, err := TranslateInbound(baseCfg(map[string]any{"fec": true}), nil)
	if err != nil {
		t.Fatal(err)
	}
	withUpstream, err := TranslateInbound(baseCfg(map[string]any{"upstream": "198.51.100.20:19502"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	seenHashes := map[string]string{
		minimal.ConfigHash:      "minimal",
		withObfs.ConfigHash:     "obfs",
		withFEC.ConfigHash:      "fec",
		withUpstream.ConfigHash: "upstream",
		ipv6DNS.ConfigHash:      "dns",
	}
	if len(seenHashes) != 5 {
		t.Fatalf("expected 5 distinct config hashes, got %d: %v", len(seenHashes), seenHashes)
	}
}

func TestTranslateTsubasaRejectsInvalid(t *testing.T) {
	cases := []struct {
		name    string
		raw     map[string]any
		routing *core.Routing
	}{
		{"obfs_salamander", map[string]any{"obfs": "salamander"}, nil},
		{"obfs_obfs2", map[string]any{"obfs": "obfs2"}, nil},
		{"obfs_xor", map[string]any{"obfs": "xor"}, nil},
		{"obfs_int", map[string]any{"obfs": 123}, nil},
		{"obfs_bool", map[string]any{"obfs": true}, nil},
		{"fec_string", map[string]any{"fec": "true"}, nil},
		{"fec_int", map[string]any{"fec": 1}, nil},
		{"network_tcp", map[string]any{"network": "tcp"}, nil},
		{"network_int", map[string]any{"network": 123}, nil},
		{"upstream_bad", map[string]any{"upstream": "bad"}, nil},
		{"upstream_port_zero", map[string]any{"upstream": "127.0.0.1:0"}, nil},
		{"upstream_port_overflow", map[string]any{"upstream": "127.0.0.1:70000"}, nil},
		{"upstream_empty_host", map[string]any{"upstream": ":443"}, nil},
		{"upstream_int", map[string]any{"upstream": 123}, nil},
		{"dns_domain", map[string]any{"dns": "example.com:53"}, nil},
		{"dns_no_port", map[string]any{"dns": "1.1.1.1"}, nil},
		{"dns_port_zero", map[string]any{"dns": "1.1.1.1:0"}, nil},
		{"dns_int", map[string]any{"dns": 123}, nil},
		{"cert_mode", map[string]any{"cert_mode": "self"}, nil},
		{"cert_pem", map[string]any{"cert_pem": "dummy-cert"}, nil},
		{"cert_path", map[string]any{"cert_path": "/tmp/cert.pem"}, nil},
		{"key_path", map[string]any{"key_path": "/tmp/key.pem"}, nil},
		{"key_pem", map[string]any{"key_pem": "dummy-key"}, nil},
		{"allow_private", map[string]any{"allow_private": true}, nil},
		{"unknown_key", map[string]any{"unknown_key": 1}, nil},
		{"raw_final_block", map[string]any{"final": "block"}, nil},
		{"raw_outbounds", map[string]any{"outbounds": []any{map[string]any{"tag": "proxy"}}}, nil},
		{"routing_non_direct", map[string]any{}, &core.Routing{Final: "block"}},
		{"speed_limit_kbps", map[string]any{"speed_limit_kbps": 1024}, nil},
		{"bandwidth_limit_mbps", map[string]any{"bandwidth_limit_mbps": 10}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &core.InboundConfig{
				Tag:      "tsubasa-invalid",
				Protocol: "tsubasa",
				Listen:   "198.51.100.10",
				Port:     8443,
				Raw:      tc.raw,
			}
			if _, err := TranslateInbound(cfg, tc.routing); err == nil {
				t.Fatalf("expected error for case %s, got nil", tc.name)
			}
		})
	}
}

func TestTsubasaWorkersFallbackSingleCore(t *testing.T) {
	spec, err := TranslateInbound(&core.InboundConfig{
		Tag:      "tsubasa-w",
		Protocol: "tsubasa",
		Listen:   "198.51.100.10",
		Port:     8443,
		Raw:      map[string]any{"obfs": "tls", "fec": true},
	}, nil)
	if err != nil {
		t.Fatalf("TranslateInbound failed: %v", err)
	}

	mustCfg := func(raw string) WorkersConfig {
		t.Helper()
		c, parseErr := ParseWorkersSpec(raw)
		if parseErr != nil {
			t.Fatalf("ParseWorkersSpec(%q) failed: %v", raw, parseErr)
		}
		return c
	}

	cases := []struct {
		name       string
		cfg        WorkersConfig
		wantReason string
	}{
		{"auto", mustCfg("auto"), "protocol_unsupported"},
		{"fixed_2", mustCfg("2"), "protocol_unsupported"},
		{"fixed_4", mustCfg("4"), "protocol_unsupported"},
		{"default", mustCfg(""), "default_conservative"},
		{"fixed_1", mustCfg("1"), "configured_single"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := decideWorkers(spec, nil, tc.cfg, 4)
			if dec.Effective != 1 || dec.PinWorkers || dec.FallbackReason != tc.wantReason {
				t.Fatalf("got decision=%+v want effective=1 pin=false reason=%q", dec, tc.wantReason)
			}
			args := appendWorkerArgs(append([]string(nil), spec.Args...), dec)
			if slices.Contains(args, "--workers") || slices.Contains(args, "--pin-workers") {
				t.Fatalf("appendWorkerArgs unexpectedly appended worker flags: %v", args)
			}
		})
	}
}

func TestTsubasaRenderUsersAndHotReload(t *testing.T) {
	u1 := "00000000-0000-4000-8000-000000000001"
	u2 := "00000000-0000-4000-8000-000000000002"
	spec, err := TranslateInbound(&core.InboundConfig{
		Tag:      "tsubasa-users",
		Protocol: "tsubasa",
		Listen:   "127.0.0.1",
		Port:     8443,
		Raw:      map[string]any{"obfs": "tls", "fec": true},
	}, nil)
	if err != nil {
		t.Fatalf("TranslateInbound failed: %v", err)
	}

	rendered, secrets, err := RenderUsersFile(spec, []core.User{
		{ID: 2, UUID: u2},
		{ID: 1, UUID: u1, DeviceLimit: 3},
	})
	if err != nil {
		t.Fatalf("RenderUsersFile failed: %v", err)
	}
	wantText := "# v6-users-file\nuser\t1\tpassword\t" + u1 + "\nuser\t2\tpassword\t" + u2 + "\nlimit\t1\tdevices\t3\n"
	if string(rendered) != wantText {
		t.Fatalf("rendered=%q want %q", string(rendered), wantText)
	}
	if !slices.Contains(secrets, u1) || !slices.Contains(secrets, u2) {
		t.Fatalf("secrets missing user UUIDs: %v", secrets)
	}
	redactor := NewRedactor()
	redactor.SetSecrets(secrets)
	redacted := redactor.Redact("leak " + u1 + " and " + u2)
	if strings.Contains(redacted, u1) || strings.Contains(redacted, u2) {
		t.Fatalf("redactor failed to mask UUIDs: %q", redacted)
	}

	var logBuf syncLogBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e := NewEngine(Options{
		BinPath:                 helperScript(t),
		StateDir:                t.TempDir(),
		ProbeABI:                false,
		ProbeABISet:             true,
		TrafficFlushIntervalSec: 1,
		Workers:                 "auto",
		NumCPU:                  func() int { return 4 },
		Logger:                  logger,
	})
	if err := e.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	drained := false
	t.Cleanup(func() {
		if !drained {
			_, _ = e.CloseAndDrainTraffic()
		}
	})

	cfg := &core.InboundConfig{
		Tag:      "tsubasa-live",
		Protocol: "tsubasa",
		Listen:   "127.0.0.1",
		Port:     testPort(t),
		Raw:      map[string]any{"obfs": "tls", "fec": true},
	}
	if err := e.ApplyInboundWithUsers(cfg, nil, []core.User{{ID: 1, UUID: u1}}); err != nil {
		t.Fatalf("ApplyInboundWithUsers failed: %v", err)
	}
	logs := logBuf.String()
	for _, want := range []string{"v6 inbound single worker", "protocol=tsubasa", "reason=protocol_unsupported"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("expected log %q in:\n%s", want, logs)
		}
	}

	e.mu.Lock()
	state := e.inbounds["tsubasa-live"]
	e.mu.Unlock()
	if state == nil || state.process == nil {
		t.Fatal("tsubasa child process did not start")
	}
	usersPath := filepath.Join(state.dir, "users.tab")
	checkUsers := func(stage string, mustHave, mustLack []string) {
		t.Helper()
		raw, readErr := os.ReadFile(usersPath)
		if readErr != nil {
			t.Fatalf("%s: read users.tab failed: %v", stage, readErr)
		}
		text := string(raw)
		for _, sub := range mustHave {
			if !strings.Contains(text, sub) {
				t.Fatalf("%s: users.tab missing %q: %q", stage, sub, text)
			}
		}
		for _, sub := range mustLack {
			if strings.Contains(text, sub) {
				t.Fatalf("%s: users.tab unexpectedly contains %q: %q", stage, sub, text)
			}
		}
	}
	checkUsers("initial", []string{"user\t1\tpassword\t" + u1}, []string{u2})

	if err := e.AddUsers("tsubasa-live", []core.User{{ID: 2, UUID: u2}}); err != nil {
		t.Fatalf("AddUsers failed: %v", err)
	}
	checkUsers("after_add", []string{"user\t1\tpassword\t" + u1, "user\t2\tpassword\t" + u2}, nil)

	if err := e.UpsertUsers("tsubasa-live", []core.User{{ID: 1, UUID: u1}, {ID: 2, UUID: u2}}); err != nil {
		t.Fatalf("UpsertUsers failed: %v", err)
	}
	checkUsers("after_upsert", []string{"user\t1\tpassword\t" + u1, "user\t2\tpassword\t" + u2}, nil)

	if err := e.DelUsers("tsubasa-live", []string{u1}); err != nil {
		t.Fatalf("DelUsers failed: %v", err)
	}
	checkUsers("after_del", []string{"user\t2\tpassword\t" + u2}, []string{u1})

	traffic, err := e.GetTraffic("tsubasa-live")
	if err != nil || len(traffic) == 0 {
		t.Fatalf("GetTraffic got traffic=%+v err=%v", traffic, err)
	}
	drained = true
	if _, err := e.CloseAndDrainTraffic(); err != nil {
		t.Fatalf("CloseAndDrainTraffic failed: %v", err)
	}
}
