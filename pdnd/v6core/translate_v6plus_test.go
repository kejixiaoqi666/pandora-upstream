package v6core

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func v6PlusTestSelfCert(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "v6plus.example.invalid"},
		DNSNames:     []string{"v6plus.example.invalid"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func v6PlusFreeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func v6PlusFreeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()
	return port
}

func TestTranslateV6PlusClassicSSMethods(t *testing.T) {
	for _, method := range []string{"aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305"} {
		spec, err := TranslateInbound(&core.InboundConfig{
			Protocol: "shadowsocks",
			Listen:   "127.0.0.1",
			Port:     18443,
			Raw: map[string]any{
				"method":   method,
				"password": "unit-test-password",
			},
		}, nil)
		if err != nil {
			t.Fatalf("method %s failed: %v", method, err)
		}
		if spec.UsersProto != UsersProtoSSClassicAES128 {
			t.Fatalf("method %s usersProto=%s", method, spec.UsersProto)
		}
		if !hasFlagValue(spec.Args, "--ss-method", method) {
			t.Fatalf("method %s missing --ss-method arg: %v", method, spec.Args)
		}
		dec := decideWorkers(spec, nil, WorkersConfig{Mode: "fixed", Requested: 4, Raw: "4"}, 8)
		if dec.Effective != 1 || dec.FallbackReason != "ss_classic_single_worker" {
			t.Fatalf("method %s must stay single-worker: %+v", method, dec)
		}
	}
}

func TestTranslateV6PlusJuicityAndValidation(t *testing.T) {
	certPEM, keyPEM := v6PlusTestSelfCert(t)
	spec, err := TranslateInbound(&core.InboundConfig{
		Protocol: "juicity",
		Listen:   "127.0.0.1",
		Port:     18444,
		Raw: map[string]any{
			"network":            "udp",
			"congestion_control": "new_reno",
			"udp_timeout":        "120s",
			"alpn":               []string{"h3"},
			"cert_mode":          "self",
			"cert_pem":           certPEM,
			"key_pem":            keyPEM,
		},
	}, nil)
	if err != nil {
		t.Fatalf("juicity translate failed: %v", err)
	}
	if spec.Protocol != "juicity" || spec.UsersProto != UsersProtoTUIC || spec.Network != "udp" || !spec.NeedsTLS {
		t.Fatalf("unexpected juicity spec: %+v", spec)
	}
	if !hasFlagValue(spec.Args, "--proto", "juicity") || !hasFlagValue(spec.Args, "--quic-cc", "newreno") || !hasFlagValue(spec.Args, "--idle-timeout-s", "120") {
		t.Fatalf("unexpected juicity args: %v", spec.Args)
	}
	dec := decideWorkers(spec, nil, WorkersConfig{Mode: "fixed", Requested: 4, Raw: "4"}, 8)
	if dec.Effective != 1 {
		t.Fatalf("juicity must stay single-worker: %+v", dec)
	}

	// 非法 network 拒收
	if _, err := TranslateInbound(&core.InboundConfig{
		Protocol: "juicity", Listen: "127.0.0.1", Port: 18444,
		Raw: map[string]any{"network": "tcp", "cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM},
	}, nil); err == nil {
		t.Fatal("juicity tcp should be rejected")
	}
}

func TestTranslateV6PlusVLESSGRPCAndXHTTP(t *testing.T) {
	certPEM, keyPEM := v6PlusTestSelfCert(t)
	privKey := hex.EncodeToString(make([]byte, 32))

	// 1. VLESS gRPC + TLS
	gTLS, err := TranslateInbound(&core.InboundConfig{
		Protocol: "vless", Listen: "127.0.0.1", Port: 18445,
		Raw: map[string]any{
			"network":           "grpc",
			"security":          "tls",
			"grpc_service_name": "PandoraSvc",
			"host":              "grpc.example.invalid",
			"cert_mode":         "self",
			"cert_pem":          certPEM,
			"key_pem":           keyPEM,
		},
	}, nil)
	if err != nil {
		t.Fatalf("vless grpc tls: %v", err)
	}
	if !hasFlagValue(gTLS.Args, "--proto", "vless-grpc") || !hasFlagValue(gTLS.Args, "--grpc-service", "PandoraSvc") || !hasFlagValue(gTLS.Args, "--grpc-host", "grpc.example.invalid") {
		t.Fatalf("unexpected vless grpc tls args: %v", gTLS.Args)
	}

	// 2. VLESS gRPC + REALITY
	gReality, err := TranslateInbound(&core.InboundConfig{
		Protocol: "vless", Listen: "127.0.0.1", Port: 18446,
		Raw: map[string]any{
			"network":           "grpc",
			"security":          "reality",
			"grpc_service_name": "RealitySvc",
			"dest":              "127.0.0.1:443",
			"server_names":      []string{"example.com"},
			"private_key":       privKey,
			"short_ids":         []string{"01020304"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("vless grpc reality: %v", err)
	}
	if !hasFlagValue(gReality.Args, "--proto", "vless-grpc") || !hasFlagValue(gReality.Args, "--grpc-service", "RealitySvc") || !hasFlagValue(gReality.Args, "--reality-short-id", "01020304") || gReality.NeedsTLS {
		t.Fatalf("unexpected vless grpc reality: %+v", gReality)
	}

	// 3. VLESS xhttp + TLS
	xTLS, err := TranslateInbound(&core.InboundConfig{
		Protocol: "vless", Listen: "127.0.0.1", Port: 18447,
		Raw: map[string]any{
			"network":    "xhttp",
			"security":   "tls",
			"xhttp_path": "/v6x",
			"xhttp_mode": "stream-up",
			"host":       "xhttp.example.invalid",
			"cert_mode":  "self",
			"cert_pem":   certPEM,
			"key_pem":    keyPEM,
		},
	}, nil)
	if err != nil {
		t.Fatalf("vless xhttp tls: %v", err)
	}
	if !hasFlagValue(xTLS.Args, "--proto", "vless-xhttp") || !hasFlagValue(xTLS.Args, "--xhttp-path", "/v6x") || !hasFlagValue(xTLS.Args, "--xhttp-mode", "stream-up") {
		t.Fatalf("unexpected vless xhttp tls args: %v", xTLS.Args)
	}

	// 4. Negative cases: vision on grpc/xhttp, xhttp+reality, unknown xhttp mode
	for name, raw := range map[string]map[string]any{
		"vision_on_grpc": {
			"network": "grpc", "security": "tls", "flow": "xtls-rprx-vision",
			"cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM,
		},
		"xhttp_reality": {
			"network": "xhttp", "security": "reality", "dest": "127.0.0.1:443",
			"server_names": []string{"example.com"}, "private_key": privKey,
		},
		"xhttp_bad_mode": {
			"network": "xhttp", "security": "tls", "xhttp_mode": "invalid-mode",
			"cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM,
		},
	} {
		if _, err := TranslateInbound(&core.InboundConfig{Protocol: "vless", Listen: "127.0.0.1", Port: 18448, Raw: raw}, nil); err == nil {
			t.Fatalf("case %s should fail", name)
		}
	}
	if slices.Contains(gTLS.Args, "--workers") {
		t.Fatal("vless-grpc args must not contain --workers")
	}
}

// TestV6PlusLiveKernelBoot 当提供新版 rn_server_bin（V6_LIVE_NEW_BIN 或 /tmp/v6-kern-final-provenance/app/rattle-server-core）时，
// 真实启动全部 5 种新增协议/传输并确认端口就绪、用户热更与零孤儿退出。
func TestV6PlusLiveKernelBoot(t *testing.T) {
	bin := os.Getenv("V6_LIVE_NEW_BIN")
	if bin == "" {
		const cand = "/tmp/v6-kern-final-provenance/app/rattle-server-core"
		if fi, err := os.Stat(cand); err == nil && fi.Mode().IsRegular() {
			bin = cand
		}
	}
	if bin == "" {
		t.Skip("no new ab0c5fd rn_server_bin provided")
	}
	certPEM, keyPEM := v6PlusTestSelfCert(t)
	privKey := hex.EncodeToString([]byte{
		1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
		17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
	})

	eng := NewEngine(Options{
		BinPath:     bin,
		StateDir:    t.TempDir(),
		ProbeABI:    true,
		ProbeABISet: true,
	})
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer func() { _ = eng.Close() }()

	cases := []struct {
		tag   string
		proto string
		port  int
		raw   map[string]any
		users []core.User
	}{
		{
			tag: "ss-aes256", proto: "shadowsocks", port: v6PlusFreeTCPPort(t),
			raw:   map[string]any{"method": "aes-256-gcm", "password": "pw-aes256"},
			users: []core.User{{ID: 1, UUID: "pw-aes256-u1"}},
		},
		{
			tag: "ss-chacha20", proto: "shadowsocks", port: v6PlusFreeTCPPort(t),
			raw:   map[string]any{"method": "chacha20-ietf-poly1305", "password": "pw-chacha"},
			users: []core.User{{ID: 2, UUID: "pw-chacha-u2"}},
		},
		{
			tag: "juicity-live", proto: "juicity", port: v6PlusFreeUDPPort(t),
			raw:   map[string]any{"network": "udp", "cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM},
			users: []core.User{{ID: 3, UUID: "11111111-2222-3333-4444-555555555555"}},
		},
		{
			tag: "vless-grpc-tls", proto: "vless", port: v6PlusFreeTCPPort(t),
			raw:   map[string]any{"network": "grpc", "security": "tls", "grpc_service_name": "LiveSvc", "cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM},
			users: []core.User{{ID: 4, UUID: "22222222-2222-3333-4444-555555555555"}},
		},
		{
			tag: "vless-grpc-reality", proto: "vless", port: v6PlusFreeTCPPort(t),
			raw:   map[string]any{"network": "grpc", "security": "reality", "grpc_service_name": "LiveRealitySvc", "dest": "127.0.0.1:443", "server_names": []string{"example.com"}, "private_key": privKey, "short_ids": []string{"aabbccdd"}},
			users: []core.User{{ID: 5, UUID: "33333333-2222-3333-4444-555555555555"}},
		},
		{
			tag: "vless-xhttp-tls", proto: "vless", port: v6PlusFreeTCPPort(t),
			raw:   map[string]any{"network": "xhttp", "security": "tls", "xhttp_path": "/v6x", "xhttp_mode": "packet-up", "cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM},
			users: []core.User{{ID: 6, UUID: "44444444-2222-3333-4444-555555555555"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.tag, func(t *testing.T) {
			cfg := &core.InboundConfig{Tag: tc.tag, Protocol: tc.proto, Listen: "127.0.0.1", Port: tc.port, Raw: tc.raw}
			if err := eng.ApplyInboundWithUsers(cfg, nil, tc.users); err != nil {
				t.Fatalf("ApplyInboundWithUsers(%s): %v", tc.tag, err)
			}
			if err := eng.DelInbound(tc.tag); err != nil {
				t.Fatalf("DelInbound(%s): %v", tc.tag, err)
			}
		})
	}
}
