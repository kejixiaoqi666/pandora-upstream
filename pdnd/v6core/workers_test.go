package v6core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestParseWorkersSpecAndResolveEnv(t *testing.T) {
	// 解析合法值
	for _, tc := range []struct {
		raw       string
		wantReq   int
		wantEff4  int
		wantFall4 string
	}{
		{"", 0, 1, "default_conservative"}, {"  ", 0, 1, "default_conservative"},
		{"1", 1, 1, "configured_single"}, {"4", 4, 4, ""}, {"64", 64, 4, ""},
		{"auto", 0, 4, ""}, {"AUTO", 0, 4, ""},
	} {
		cfg, err := ParseWorkersSpec(tc.raw)
		if err != nil {
			t.Fatalf("ParseWorkersSpec(%q) failed: %v", tc.raw, err)
		}
		if tc.wantReq > 0 && cfg.Requested != tc.wantReq {
			t.Fatalf("Requested=%d want %d", cfg.Requested, tc.wantReq)
		}
		spec := &TranslatedInbound{Protocol: "anytls", UsersProto: UsersProtoAnyTLS, Args: []string{"--tls13-mode", "anytls"}}
		dec := decideWorkers(spec, nil, cfg, 4)
		if dec.Effective != tc.wantEff4 || dec.FallbackReason != tc.wantFall4 {
			t.Fatalf("raw=%q dec=%+v want eff=%d fall=%q", tc.raw, dec, tc.wantEff4, tc.wantFall4)
		}
	}
	for _, bad := range []string{"0", "-1", "65", "abc", "1.5"} {
		if _, err := ParseWorkersSpec(bad); err == nil {
			t.Fatalf("ParseWorkersSpec(%q) should fail", bad)
		}
	}
	bTrue, bFalse := true, false
	t.Run("config_only", func(t *testing.T) {
		t.Setenv(EnvV6Workers, "")
		t.Setenv(EnvV6PinWorkers, "")
		if w, pin, pinSet, err := ResolveWorkersEnv("4", &bFalse, "", nil); err != nil || w != "4" || !pinSet || pin {
			t.Fatalf("got w=%q pin=%v pinSet=%v err=%v", w, pin, pinSet, err)
		}
	})
	t.Run("env_overrides_config", func(t *testing.T) {
		t.Setenv(EnvV6Workers, "auto")
		t.Setenv(EnvV6PinWorkers, "true")
		if w, pin, pinSet, err := ResolveWorkersEnv("2", &bFalse, "", nil); err != nil || w != "auto" || !pinSet || !pin {
			t.Fatalf("got w=%q pin=%v pinSet=%v err=%v", w, pin, pinSet, err)
		}
	})
	t.Run("cli_overrides_env_and_config", func(t *testing.T) {
		t.Setenv(EnvV6Workers, "auto")
		t.Setenv(EnvV6PinWorkers, "true")
		if w, pin, pinSet, err := ResolveWorkersEnv("2", &bTrue, "3", &bFalse); err != nil || w != "3" || !pinSet || pin {
			t.Fatalf("got w=%q pin=%v pinSet=%v err=%v", w, pin, pinSet, err)
		}
	})
	t.Run("invalid_env_pin_rejected", func(t *testing.T) {
		t.Setenv(EnvV6Workers, "2")
		t.Setenv(EnvV6PinWorkers, "not-a-bool")
		if _, _, _, err := ResolveWorkersEnv("", nil, "", nil); err == nil {
			t.Fatal("expected invalid pin env error")
		}
	})
}

func TestDecideWorkersProtocolMatrix(t *testing.T) {
	privHex := strings.Repeat("ab", 32)
	ssKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 16)))
	certRaw := map[string]any{"cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	withCert := func(m map[string]any) map[string]any {
		out := make(map[string]any, len(m)+len(certRaw))
		for k, v := range certRaw {
			out[k] = v
		}
		for k, v := range m {
			out[k] = v
		}
		return out
	}

	mustSpec := func(raw string) WorkersConfig {
		t.Helper()
		c, err := ParseWorkersSpec(raw)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	autoCfg, fixed2Cfg, fixed4Cfg, fixed8Cfg, defaultCfg := mustSpec("auto"), mustSpec("2"), mustSpec("4"), mustSpec("8"), mustSpec("")

	// 支持多核的协议矩阵
	supported := []struct {
		name string
		cfg  *core.InboundConfig
	}{
		{"vless_reality", &core.InboundConfig{Protocol: "vless", Port: 443, Raw: map[string]any{"security": "reality", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": privHex, "short_ids": []any{"abcd"}, "flow": "xtls-rprx-vision"}}},
		{"anytls", &core.InboundConfig{Protocol: "anytls", Port: 8443, Raw: withCert(map[string]any{"network": "tcp", "tls": true})}},
		{"fless_symmetric", &core.InboundConfig{Protocol: "fless", Port: 443, Raw: map[string]any{"security": "reality", "wire_version": 1, "network": "tcp", "carrier": "direct", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": privHex}}},
		{"naive", &core.InboundConfig{Protocol: "naive", Port: 8444, Raw: withCert(map[string]any{"network": "tcp", "tls": true, "security": "none"})}},
		{"tuic", &core.InboundConfig{Protocol: "tuic", Port: 8445, Raw: withCert(map[string]any{"network": "udp"})}},
		{"hysteria2_no_obfs", &core.InboundConfig{Protocol: "hysteria2", Port: 8446, Raw: withCert(map[string]any{"network": "udp"})}},
		{"hy3_portpool_no_obfs", &core.InboundConfig{Protocol: "hy3", Port: 8447, Raw: withCert(map[string]any{"network": "udp", "hy3_mode": "turbo", "hy3_caps": []string{"portpool"}, "hop_ports": "2000-2010"})}},
	}
	for _, tc := range supported {
		t.Run("supported_"+tc.name, func(t *testing.T) {
			spec, err := TranslateInbound(tc.cfg, nil)
			if err != nil {
				t.Fatalf("TranslateInbound(%s) failed: %v", tc.name, err)
			}
			for _, wtc := range []struct {
				name   string
				wcfg   WorkersConfig
				numCPU int
				want   int
			}{
				{"auto_4", autoCfg, 4, 4},
				{"fixed2_4", fixed2Cfg, 4, 2},
			} {
				dec := decideWorkers(spec, nil, wtc.wcfg, wtc.numCPU)
				if dec.Effective != wtc.want || !dec.PinWorkers || dec.FallbackReason != "" || dec.MultiWorkerNote != "" {
					t.Fatalf("%s/%s: got Effective=%d Pin=%v Reason=%q Note=%q", tc.name, wtc.name, dec.Effective, dec.PinWorkers, dec.FallbackReason, dec.MultiWorkerNote)
				}
				args := appendWorkerArgs(append([]string(nil), spec.Args...), dec)
				if !hasFlagValue(args, "--workers", strconv.Itoa(wtc.want)) || !slices.Contains(args, "--pin-workers") {
					t.Fatalf("%s/%s: unexpected args=%v", tc.name, wtc.name, args)
				}
			}
		})
	}

	// 不支持多核必须回退到 1
	unsupported := []struct {
		name       string
		cfg        *core.InboundConfig
		addArg     string
		wantReason string
	}{
		{"fless_asymmetric", &core.InboundConfig{Protocol: "fless", Listen: "203.0.113.1", Port: 443, Raw: map[string]any{"security": "reality", "wire_version": 1, "network": "tcp", "carrier": "ftps", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": privHex, "topology": "asymmetric", "scope": strings.Repeat("01", 16), "additional_listeners": []map[string]any{{"listen": "203.0.113.2", "carrier": "direct"}}}}, "", "fless_asymmetric_unsupported"},
		{"hy2_salamander", &core.InboundConfig{Protocol: "hysteria2", Port: 8448, Raw: withCert(map[string]any{"network": "udp", "obfs": map[string]any{"type": "salamander", "password": "pw"}})}, "", "quic_obfs_or_ext_unsupported"},
		{"hy3_obfs2", &core.InboundConfig{Protocol: "hy3", Port: 8449, Raw: withCert(map[string]any{"network": "udp", "hy3_caps": []string{"obfs2"}, "obfs": map[string]any{"type": "obfs2", "password": "pw"}})}, "", "quic_obfs_or_ext_unsupported"},
		{"hy3_tcp_fallback", &core.InboundConfig{Protocol: "hy3", Port: 8450, Raw: withCert(map[string]any{"network": "udp", "hy3_caps": "fec,tcp-fallback"})}, "", "quic_obfs_or_ext_unsupported"},
		{"shadowsocks_udp", &core.InboundConfig{Protocol: "shadowsocks", Port: 8388, Raw: map[string]any{"method": "2022-blake3-aes-128-gcm", "password": ssKey}}, "", "ss2022_udp_unsupported"},
		{"fraw", &core.InboundConfig{Protocol: "fraw", Port: 8451, Raw: withCert(map[string]any{"wire_version": 1, "mode": "datachannel", "tls": true, "network": "tcp"})}, "", "protocol_unsupported"},
		{"mieru", &core.InboundConfig{Protocol: "mieru", Port: 8452, Raw: map[string]any{"transport": "tcp"}}, "", "protocol_unsupported"},
		{"manual_quic_retry", &core.InboundConfig{Protocol: "tuic", Port: 8453, Raw: withCert(map[string]any{"network": "udp"})}, "--quic-retry", "quic_retry_unsupported"},
	}
	for _, tc := range unsupported {
		t.Run("fallback_"+tc.name, func(t *testing.T) {
			spec, err := TranslateInbound(tc.cfg, nil)
			if err != nil {
				t.Fatalf("TranslateInbound(%s) failed: %v", tc.name, err)
			}
			if tc.addArg != "" {
				spec.Args = append(spec.Args, tc.addArg)
			}
			dec := decideWorkers(spec, nil, autoCfg, 4)
			if dec.Effective != 1 || dec.FallbackReason != tc.wantReason {
				t.Fatalf("%s: got Effective=%d Reason=%q want 1/%q", tc.name, dec.Effective, dec.FallbackReason, tc.wantReason)
			}
			args := appendWorkerArgs(append([]string(nil), spec.Args...), dec)
			if slices.Contains(args, "--workers") {
				t.Fatalf("%s: fallback should not pass --workers, args=%v", tc.name, args)
			}
		})
	}

	anySpec, err := TranslateInbound(supported[1].cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 单核回退
	for _, wc := range []WorkersConfig{autoCfg, fixed4Cfg} {
		dec := decideWorkers(anySpec, nil, wc, 1)
		if dec.Effective != 1 || dec.FallbackReason != "single_cpu" {
			t.Fatalf("single_cpu failed: %+v", dec)
		}
	}
	// 超核数裁剪
	clamped := decideWorkers(anySpec, nil, fixed8Cfg, 2)
	if clamped.Effective != 2 || clamped.MultiWorkerNote != "clamped_to_cpu" {
		t.Fatalf("clamp failed: %+v", clamped)
	}
	// 默认保守策略
	defDec := decideWorkers(anySpec, nil, defaultCfg, 4)
	if defDec.Effective != 1 || defDec.FallbackReason != "default_conservative" {
		t.Fatalf("default conservative failed: %+v", defDec)
	}
	// device_limit / speed_limit / conn_limit 能力闸门及优先级
	devDec := decideWorkers(anySpec, []core.User{{ID: 1, UUID: "u1", DeviceLimit: 2}}, autoCfg, 4)
	if devDec.Effective != 1 || devDec.FallbackReason != "device_limit_per_worker_not_shared" {
		t.Fatalf("device limit gate failed: %+v", devDec)
	}
	speedDec := decideWorkers(anySpec, []core.User{{ID: 1, UUID: "u1", SpeedLimit: 1024}}, autoCfg, 4)
	if speedDec.Effective != 1 || speedDec.FallbackReason != "speed_limit_per_worker_not_shared" {
		t.Fatalf("speed limit gate failed: %+v", speedDec)
	}
	connDec := decideWorkers(anySpec, []core.User{{ID: 1, UUID: "u1", ConnLimit: 16}}, autoCfg, 4)
	if connDec.Effective != 1 || connDec.FallbackReason != "conn_limit_per_worker_not_shared" {
		t.Fatalf("conn limit gate failed: %+v", connDec)
	}
	speedConnDec := decideWorkers(anySpec, []core.User{{ID: 1, UUID: "u1", ConnLimit: 16}, {ID: 2, UUID: "u2", SpeedLimit: 512}}, autoCfg, 4)
	if speedConnDec.Effective != 1 || speedConnDec.FallbackReason != "speed_limit_per_worker_not_shared" {
		t.Fatalf("speed+conn limit gate priority failed: %+v", speedConnDec)
	}
	allDec := decideWorkers(anySpec, []core.User{{ID: 1, UUID: "u1", ConnLimit: 16}, {ID: 2, UUID: "u2", SpeedLimit: 512}, {ID: 3, UUID: "u3", DeviceLimit: 2}}, autoCfg, 4)
	if allDec.Effective != 1 || allDec.FallbackReason != "device_limit_per_worker_not_shared" {
		t.Fatalf("all limit gate priority failed: %+v", allDec)
	}
	// PinWorkersSet=true, PinWorkers=false 时不传 --pin-workers
	noPinCfg := fixed2Cfg
	noPinCfg.PinWorkers = false
	noPinCfg.PinWorkersSet = true
	noPinDec := decideWorkers(anySpec, nil, noPinCfg, 4)
	noPinArgs := appendWorkerArgs(append([]string(nil), anySpec.Args...), noPinDec)
	if !hasFlagValue(noPinArgs, "--workers", "2") || slices.Contains(noPinArgs, "--pin-workers") {
		t.Fatalf("noPinArgs=%v", noPinArgs)
	}
}

func TestDecideWorkersVLESSRealityAndDeviceLimit(t *testing.T) {
	privHex := strings.Repeat("ab", 32)
	autoCfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	devUsers := []core.User{{ID: 1, UUID: "u-limit", DeviceLimit: 2}}
	cases := []struct {
		name       string
		spec       *TranslatedInbound
		users      []core.User
		wantEff    int
		wantPin    bool
		wantReason string
	}{
		{"args_key_file", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode", "--reality-private-key-file", "/tmp/reality.key"}}, nil, 4, true, ""},
		{"secret_key_file", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode"}, SecretFiles: []SecretFile{{Flag: "--reality-private-key-file", Name: "reality.key", Content: []byte(privHex)}}}, nil, 4, true, ""},
		{"args_inline_key", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode", "--reality-private-key", privHex}}, nil, 4, true, ""},
		{"no_key_rejected", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode"}}, nil, 1, false, "protocol_unsupported"},
		{"tls13_without_key_rejected", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode", "--tls13-mode", "vless"}}, nil, 1, false, "protocol_unsupported"},
		{"empty_inline_key_rejected", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode", "--reality-private-key="}}, nil, 1, false, "protocol_unsupported"},
		{"reality_router_rejected", &TranslatedInbound{Protocol: "vless", Args: []string{"--proto", "reality-router"}}, nil, 1, false, "protocol_unsupported"},
		{"args_key_file_device_limit", &TranslatedInbound{Protocol: "vless", Args: []string{"--reality-mode", "--reality-private-key-file", "/tmp/reality.key"}}, devUsers, 1, false, "device_limit_per_worker_not_shared"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := decideWorkers(tc.spec, tc.users, autoCfg, 4)
			if dec.Effective != tc.wantEff || dec.PinWorkers != tc.wantPin || dec.FallbackReason != tc.wantReason || dec.MultiWorkerNote != "" {
				t.Fatalf("%s: got %+v want eff=%d pin=%v reason=%q note=\"\"", tc.name, dec, tc.wantEff, tc.wantPin, tc.wantReason)
			}
		})
	}
	t.Run("translated_vless_reality_vision_device_limit", func(t *testing.T) {
		cfg := &core.InboundConfig{Protocol: "vless", Port: 443, Raw: map[string]any{"security": "reality", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": privHex, "short_ids": []any{"abcd"}, "flow": "xtls-rprx-vision"}}
		spec, err := TranslateInbound(cfg, nil)
		if err != nil {
			t.Fatalf("TranslateInbound failed: %v", err)
		}
		dec := decideWorkers(spec, devUsers, autoCfg, 4)
		if dec.Effective != 1 || dec.PinWorkers || dec.FallbackReason != "device_limit_per_worker_not_shared" || dec.MultiWorkerNote != "" {
			t.Fatalf("got %+v want eff=1 pin=false reason=device_limit_per_worker_not_shared", dec)
		}
	})
}

func TestMultiWorkerTrafficParserAndAccounting(t *testing.T) {
	newEngineState := func(eff int) (*Engine, *inboundState) {
		e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
		st := &inboundState{
			tag: "x", epoch: 1, workerDecision: WorkerDecision{Effective: eff},
			lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{},
			byID: map[int64]core.User{}, online: map[int64][]string{},
			trafficNotify: make(chan uint64, 8), onlineNotify: make(chan uint64, 8),
		}
		e.inbounds["x"] = st
		return e, st
	}
	feed := func(p *stderrParser, lines ...string) {
		for _, l := range lines {
			p.parseLine(l)
		}
	}
	t.Run("labeled_worker", func(t *testing.T) {
		e, st := newEngineState(2)
		p := newStderrParserWithWorkers(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { e.commitTraffic("x", 1, s) }, nil, nil, true)
		feed(p,
			"user_traffic_snap_begin seq=1 count=1 dropped=0 worker=0", "user_traffic_snap user_id=10 gen=1 up=100 down=200 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=1 count=1 dropped=0 worker=1", "user_traffic_snap user_id=10 gen=1 up=300 down=400 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=2 count=1 dropped=0 worker=0", "user_traffic_snap user_id=10 gen=1 up=150 down=260 final=0", "user_traffic_snap_end seq=2",
			"user_traffic_snap_begin seq=2 count=1 dropped=0 worker=1", "user_traffic_snap user_id=10 gen=1 up=380 down=490 final=0", "user_traffic_snap_end seq=2",
		)
		if got := takePending(st); len(got) != 1 || got[0].Upload != 530 || got[0].Download != 750 {
			t.Fatalf("labeled worker traffic=%+v want up=530 down=750", got)
		}
	})
	t.Run("labeled_pid", func(t *testing.T) {
		e, st := newEngineState(2)
		p := newStderrParserWithWorkers(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { e.commitTraffic("x", 1, s) }, nil, nil, true)
		feed(p,
			"user_traffic_snap_begin seq=1 count=1 dropped=0 pid=1001", "user_traffic_snap user_id=10 gen=1 up=120 down=220 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=1 count=1 dropped=0 pid=1002", "user_traffic_snap user_id=10 gen=1 up=80 down=90 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=2 count=1 dropped=0 pid=1001", "user_traffic_snap user_id=10 gen=1 up=200 down=300 final=0", "user_traffic_snap_end seq=2",
		)
		if got := takePending(st); len(got) != 1 || got[0].Upload != 280 || got[0].Download != 390 {
			t.Fatalf("labeled pid traffic=%+v want up=280 down=390", got)
		}
	})
	t.Run("unlabeled_multi_worker_slots", func(t *testing.T) {
		e, st := newEngineState(2)
		p := newStderrParserWithWorkers(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { e.commitTraffic("x", 1, s) }, nil, nil, true)
		feed(p,
			"user_traffic_snap_begin seq=1 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=100 down=200 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=1 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=300 down=400 final=0", "user_traffic_snap_end seq=1",
		)
		if got1 := takePending(st); len(got1) != 1 || got1[0].Upload != 400 || got1[0].Download != 600 {
			t.Fatalf("unlabeled multi seq=1 traffic=%+v want up=400 down=600", got1)
		}
		feed(p,
			"user_traffic_snap_begin seq=2 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=150 down=260 final=0", "user_traffic_snap_end seq=2",
			"user_traffic_snap_begin seq=2 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=380 down=490 final=0", "user_traffic_snap_end seq=2",
		)
		if got2 := takePending(st); len(got2) != 1 || got2[0].Upload != 130 || got2[0].Download != 150 {
			t.Fatalf("unlabeled multi seq=2 delta=%+v want up=130 down=150", got2)
		}
	})
	t.Run("unlabeled_single_worker_dedup", func(t *testing.T) {
		e, st := newEngineState(1)
		p := newStderrParserWithWorkers(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { e.commitTraffic("x", 1, s) }, nil, nil, false)
		feed(p,
			"user_traffic_snap_begin seq=1 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=100 down=200 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=1 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=300 down=400 final=0", "user_traffic_snap_end seq=1",
			"user_traffic_snap_begin seq=2 count=1 dropped=0", "user_traffic_snap user_id=10 gen=1 up=150 down=260 final=0", "user_traffic_snap_end seq=2",
		)
		if got := takePending(st); len(got) != 1 || got[0].Upload != 150 || got[0].Download != 260 {
			t.Fatalf("single worker dedup traffic=%+v want up=150 down=260", got)
		}
	})
}

func TestMultiWorkerOnlineUnion(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	st := &inboundState{
		tag: "x", epoch: 1, workerDecision: WorkerDecision{Effective: 2},
		lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{},
		byID: map[int64]core.User{}, online: map[int64][]string{},
		trafficNotify: make(chan uint64, 8), onlineNotify: make(chan uint64, 8),
	}
	e.inbounds["x"] = st
	p := newStderrParserWithWorkers(1, noopRedactor{}, slog.New(slog.DiscardHandler), nil, func(s onlineSnapshot) { e.commitOnline("x", 1, s) }, nil, true)
	for _, line := range []string{
		"user_online_begin seq=1 users=1 devices=2 worker=0", "user_online user_id=1 device=203.0.113.10 conns=1 source=main", "user_online user_id=1 device=203.0.113.11 conns=1 source=main", "user_online_end seq=1",
		"user_online_begin seq=1 users=1 devices=2 worker=1", "user_online user_id=1 device=203.0.113.11 conns=1 source=main", "user_online user_id=1 device=2001:db8::/64 conns=1 source=main", "user_online_end seq=1",
	} {
		p.parseLine(line)
	}
	got := e.OnlineIPs("x")[1]
	if want := []string{"2001:db8::/64", "203.0.113.10", "203.0.113.11"}; !slices.Equal(got, want) {
		t.Fatalf("online union=%v want %v", got, want)
	}
}

func serveHelperSignals(out *os.File, readIDs func() []uint64, workerLabel string) {
	var tSeq, oSeq uint64
	suffix := ""
	if workerLabel != "" {
		suffix = " worker=" + workerLabel
	}
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, sigHUP, sigWINCH, sigURG, sigTERM)
	defer signal.Stop(sigs)
	if workerLabel != "" {
		_, _ = fmt.Fprintln(out, "worker_ready")
	}
	emitTraffic := func(final int, offUp, offDown uint64) {
		tSeq++
		ids := readIDs()
		_, _ = fmt.Fprintf(out, "user_traffic_snap_begin seq=%d count=%d dropped=0%s\n", tSeq, len(ids), suffix)
		for _, id := range ids {
			_, _ = fmt.Fprintf(out, "user_traffic_snap user_id=%d gen=1 up=%d down=%d final=%d\n", id, tSeq*50+offUp, tSeq*80+offDown, final)
		}
		_, _ = fmt.Fprintf(out, "user_traffic_snap_end seq=%d\n", tSeq)
	}
	for sig := range sigs {
		switch sig {
		case sigHUP:
			_, _ = fmt.Fprintf(out, "users_reload ok=1%s\n", suffix)
		case sigWINCH:
			emitTraffic(0, 0, 0)
		case sigURG:
			oSeq++
			dev := "99"
			if workerLabel != "" {
				dev = workerLabel
			}
			_, _ = fmt.Fprintf(out, "user_online_begin seq=%d users=1 devices=1%s\nuser_online user_id=1 device=203.0.113.%s conns=1 source=main\nuser_online_end seq=%d\n", oSeq, suffix, dev, oSeq)
		case sigTERM:
			emitTraffic(1, 10, 20)
			return
		}
	}
}

func TestV6MultiWorkerHelperProcess(t *testing.T) {
	role := os.Getenv("V6_MC_ROLE")
	if role != "master" && role != "worker" {
		return
	}
	readUserIDs := func() []uint64 {
		f, err := os.Open(os.Getenv("V6_MC_USERS"))
		if err != nil {
			return []uint64{1}
		}
		defer f.Close()
		seen, ids := map[uint64]bool{}, []uint64{}
		for sc := bufio.NewScanner(f); sc.Scan(); {
			if fields := strings.Split(sc.Text(), "\t"); len(fields) >= 2 && fields[0] == "user" {
				if id, err := strconv.ParseUint(fields[1], 10, 64); err == nil && !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 0 {
			return []uint64{1}
		}
		return ids
	}
	if role == "worker" {
		serveHelperSignals(os.Stdout, readUserIDs, os.Getenv("V6_MC_WORKER_ID"))
		return
	}
	appendLine := func(path, line string) {
		if path == "" {
			return
		}
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	appendLine(os.Getenv("V6_MC_ARGS_LOG"), os.Getenv("V6_MC_ARGV"))
	appendLine(os.Getenv("V6_MC_PIDS_LOG"), fmt.Sprintf("master:%d", os.Getpid()))
	workers, _ := strconv.Atoi(os.Getenv("V6_MC_WORKERS"))
	if workers <= 1 {
		ln, err := net.Listen("tcp", os.Getenv("V6_MC_LISTEN"))
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "mc master listen failed: %v\n", err)
			os.Exit(1)
		}
		defer ln.Close()
		if parent := os.NewFile(uintptr(3), "parent-death"); parent != nil {
			go func() {
				_, _ = parent.Read(make([]byte, 1))
				_ = ln.Close()
				os.Exit(0)
			}()
		}
		serveHelperSignals(os.Stderr, readUserIDs, "")
		return
	}
	var outMu sync.Mutex
	var cmds []*exec.Cmd
	var relayWG sync.WaitGroup
	readyCh := make(chan struct{}, workers)
	for i := 0; i < workers; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestV6MultiWorkerHelperProcess$")
		cmd.Env = append(os.Environ(), "V6_MC_ROLE=worker", "V6_MC_WORKER_ID="+strconv.Itoa(i))
		stdout, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			os.Exit(1)
		}
		appendLine(os.Getenv("V6_MC_PIDS_LOG"), fmt.Sprintf("worker:%d", cmd.Process.Pid))
		cmds = append(cmds, cmd)
		relayWG.Add(1)
		go func() {
			defer relayWG.Done()
			var frame []string
			for sc := bufio.NewScanner(stdout); sc.Scan(); {
				line := sc.Text()
				if line == "worker_ready" {
					readyCh <- struct{}{}
					continue
				}
				if strings.HasPrefix(line, "users_reload ") {
					outMu.Lock()
					_, _ = fmt.Fprintln(os.Stderr, line)
					outMu.Unlock()
					continue
				}
				frame = append(frame, line)
				if strings.HasPrefix(line, "user_traffic_snap_end ") || strings.HasPrefix(line, "user_online_end ") {
					outMu.Lock()
					for _, fl := range frame {
						_, _ = fmt.Fprintln(os.Stderr, fl)
					}
					outMu.Unlock()
					frame = frame[:0]
				}
			}
		}()
	}
	for i := 0; i < workers; i++ {
		<-readyCh
	}
	ln, err := net.Listen("tcp", os.Getenv("V6_MC_LISTEN"))
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "mc master listen failed: %v\n", err)
		os.Exit(1)
	}
	defer ln.Close()
	stopWorkers := func() {
		for _, c := range cmds {
			if c.Process != nil {
				_ = c.Process.Signal(sigTERM)
			}
		}
		for _, c := range cmds {
			_ = c.Wait()
		}
		relayWG.Wait()
	}
	if parent := os.NewFile(uintptr(3), "parent-death"); parent != nil {
		go func() {
			_, _ = parent.Read(make([]byte, 1))
			stopWorkers()
			_ = ln.Close()
			os.Exit(0)
		}()
	}
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, sigHUP, sigWINCH, sigURG, sigTERM)
	defer signal.Stop(sigs)
	for sig := range sigs {
		for _, c := range cmds {
			if c.Process != nil {
				_ = c.Process.Signal(sig)
			}
		}
		if sig == sigTERM {
			stopWorkers()
			return
		}
	}
}

func TestMultiWorkerProcessReloadAndDowngradeAndTreeExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real signal multi-worker helper requires Unix")
	}
	cases := []struct {
		name      string
		upsert    bool
		user      core.User
		wantLimit string
	}{
		{"device_limit", false, core.User{ID: 3, UUID: "mc-user-3", DeviceLimit: 2}, "limit\t3\tdevices\t2\n"},
		{"speed_limit", false, core.User{ID: 3, UUID: "mc-user-3", SpeedLimit: 1024}, "limit\t3\tspeed_kbps\t1024\n"},
		{"conn_limit_upsert", true, core.User{ID: 2, UUID: "mc-user-2", ConnLimit: 8}, "limit\t2\tconns\t8\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			argsLog := filepath.Join(dir, "args.log")
			pidsLog := filepath.Join(dir, "pids.log")
			script := filepath.Join(dir, "v6-mc-helper.sh")
			quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
			body := "#!/bin/sh\n" +
				"argv=\"$*\"\nusers=\"\"\nlisten=\"\"\nworkers=\"1\"\n" +
				"while [ \"$#\" -gt 0 ]; do\n" +
				"  case \"$1\" in\n" +
				"    --users-file) users=\"$2\"; shift 2 ;;\n" +
				"    --listen) listen=\"$2\"; shift 2 ;;\n" +
				"    --workers) workers=\"$2\"; shift 2 ;;\n" +
				"    *) shift ;;\n" +
				"  esac\ndone\n" +
				"export V6_MC_ROLE=master V6_MC_USERS=\"$users\" V6_MC_LISTEN=\"$listen\" V6_MC_WORKERS=\"$workers\" V6_MC_ARGV=\"$argv\"\n" +
				"export V6_MC_ARGS_LOG=" + quote(argsLog) + " V6_MC_PIDS_LOG=" + quote(pidsLog) + "\n" +
				"exec " + quote(os.Args[0]) + " -test.run=^TestV6MultiWorkerHelperProcess$\n"
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}

			var logBuf bytes.Buffer
			var logMu sync.Mutex
			logger := slog.New(slog.NewTextHandler(&syncWriter{w: &logBuf, mu: &logMu}, &slog.HandlerOptions{Level: slog.LevelInfo}))
			e := NewEngine(Options{
				BinPath: script, StateDir: t.TempDir(), Logger: logger,
				ProbeABI: false, ProbeABISet: true, TrafficFlushIntervalSec: 1,
				Workers: "2", NumCPU: func() int { return 4 },
			})
			if err := e.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			certPEM, keyPEM := generateSelfSignedPEM(t)
			cfg := &core.InboundConfig{
				Tag: "mc", Protocol: "anytls", Listen: "127.0.0.1", Port: testPort(t),
				Raw: map[string]any{"network": "tcp", "tls": true, "cert_mode": "self", "cert_pem": certPEM, "key_pem": keyPEM},
			}
			if err := e.ApplyInboundWithUsers(cfg, nil, []core.User{{ID: 1, UUID: "mc-user-1"}}); err != nil {
				t.Fatal(err)
			}
			// 1. 校验首次启动传了 --workers 2 --pin-workers 并输出多核日志
			argsLines := readNonEmptyLines(t, argsLog)
			if len(argsLines) != 1 || !strings.Contains(argsLines[0], "--workers 2") || !strings.Contains(argsLines[0], "--pin-workers") {
				t.Fatalf("unexpected initial args: %v", argsLines)
			}
			logMu.Lock()
			logText := logBuf.String()
			logMu.Unlock()
			if !strings.Contains(logText, "worker") && !strings.Contains(logText, "2") {
				t.Fatalf("expected multi-worker startup log, got %q", logText)
			}
			if pids := readNonEmptyLines(t, pidsLog); len(pids) != 3 {
				t.Fatalf("expected 1 master + 2 workers in pids log, got %v", pids)
			}
			// 2. AddUsers / DelUsers 等待全部 2 个 worker 返回 users_reload ok=1
			if err := e.AddUsers("mc", []core.User{{ID: 2, UUID: "mc-user-2"}}); err != nil {
				t.Fatalf("AddUsers multi-worker failed: %v", err)
			}
			if err := e.DelUsers("mc", []string{"mc-user-1"}); err != nil {
				t.Fatalf("DelUsers multi-worker failed: %v", err)
			}
			// 3. 运行期加入/更新带用户级限制的用户自动平滑降级为单核
			var limitErr error
			if tc.upsert {
				limitErr = e.UpsertUsers("mc", []core.User{tc.user})
			} else {
				limitErr = e.AddUsers("mc", []core.User{tc.user})
			}
			if limitErr != nil {
				t.Fatalf("%s downgrade failed: %v", tc.name, limitErr)
			}
			argsLines = readNonEmptyLines(t, argsLog)
			if len(argsLines) < 2 || strings.Contains(argsLines[len(argsLines)-1], "--workers") {
				t.Fatalf("expected downgrade without --workers, args history=%v", argsLines)
			}
			e.mu.Lock()
			st := e.inbounds["mc"]
			e.mu.Unlock()
			if st == nil {
				t.Fatal("inbound mc disappeared after downgrade")
			}
			rawUsers, err := os.ReadFile(filepath.Join(st.dir, "users.tab"))
			if err != nil || !strings.Contains(string(rawUsers), tc.user.UUID) || !strings.Contains(string(rawUsers), "mc-user-2") || !strings.Contains(string(rawUsers), tc.wantLimit) {
				t.Fatalf("downgraded users.tab unexpected: %q err=%v", string(rawUsers), err)
			}
			// 4. CloseAndDrainTraffic 回收全部 master + worker（0 孤儿）并取回退出流量
			drained, err := e.CloseAndDrainTraffic()
			if err != nil {
				t.Fatalf("CloseAndDrainTraffic failed: %v", err)
			}
			if len(drained["mc"]) == 0 {
				t.Fatalf("expected drained traffic on exit, got %+v", drained)
			}
			allPIDs := readNonEmptyLines(t, pidsLog)
			if !waitFor(t, 5*time.Second, func() bool {
				for _, entry := range allPIDs {
					_, raw, ok := strings.Cut(entry, ":")
					if !ok {
						continue
					}
					pid, err := strconv.Atoi(raw)
					if err != nil {
						continue
					}
					if procAlive(pid) {
						return false
					}
				}
				return true
			}) {
				t.Fatalf("orphan process remained alive: %v", allPIDs)
			}
		})
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
func procAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}
func readNonEmptyLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
func generateSelfSignedPEM(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}
