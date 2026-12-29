package v6core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestTrafficParserRejectsIncompleteAndDeduplicatesSeq(t *testing.T) {
	var snapshots []trafficSnapshot
	p := newStderrParser(7, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { snapshots = append(snapshots, s) }, nil, nil)
	p.parseLine("user_traffic_snap_begin seq=1 count=1 dropped=0")
	p.parseLine("user_traffic_snap user_id=9 gen=1 up=10 down=20 final=0")
	p.parseLine("user_traffic_snap_end seq=1")
	p.parseLine("user_traffic_snap_begin seq=1 count=1 dropped=0")
	p.parseLine("user_traffic_snap user_id=9 gen=1 up=11 down=21 final=0")
	p.parseLine("user_traffic_snap_end seq=1")
	p.parseLine("user_traffic_snap_begin seq=2 count=2 dropped=0")
	p.parseLine("user_traffic_snap user_id=9 gen=1 up=12 down=22 final=0")
	p.parseLine("user_traffic_snap_end seq=2")
	if len(snapshots) != 1 || snapshots[0].Epoch != 7 || snapshots[0].Rows[0].Up != 10 {
		t.Fatalf("unexpected snapshots: %#v", snapshots)
	}
}

func TestTrafficGenerationAccounting(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	state := &inboundState{tag: "x", epoch: 1, lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{}, byID: map[int64]core.User{}, trafficNotify: make(chan uint64, 2)}
	e.inbounds["x"] = state
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 1, Rows: []trafficSnapshotRow{{UID: 4, Gen: 1, Up: 100, Down: 200}}})
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 2, Rows: []trafficSnapshotRow{{UID: 4, Gen: 1, Up: 90, Down: 210}}})
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 3, Rows: []trafficSnapshotRow{{UID: 4, Gen: 2, Up: 5, Down: 6, Final: true}}})
	got := takePending(state)
	if len(got) != 1 || got[0].Upload != 105 || got[0].Download != 206 {
		t.Fatalf("unexpected traffic: %#v", got)
	}
}

func TestOnlineParserValidatesDeviceCount(t *testing.T) {
	var snapshots []onlineSnapshot
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), nil, func(s onlineSnapshot) { snapshots = append(snapshots, s) }, nil)
	p.parseLine("user_online_begin seq=1 users=1 devices=2")
	p.parseLine("user_online user_id=12 device=203.0.113.1 conns=1 source=main")
	p.parseLine("user_online user_id=12 device=2001:db8::/64 conns=2 source=main")
	p.parseLine("user_online_end seq=1")
	if len(snapshots) != 1 || len(snapshots[0].Rows) != 2 {
		t.Fatalf("unexpected online snapshots: %#v", snapshots)
	}
}

func TestTrafficParser4096Rows(t *testing.T) {
	var got trafficSnapshot
	p := newStderrParser(3, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) { got = s }, nil, nil)
	p.parseLine("user_traffic_snap_begin seq=1 count=4096 dropped=0")
	for i := 1; i <= 4096; i++ {
		p.parseLine(fmt.Sprintf("user_traffic_snap user_id=%d gen=1 up=%d down=%d final=0", i, i, i*2))
	}
	p.parseLine("user_traffic_snap_end seq=1")
	if len(got.Rows) != 4096 || got.Rows[4095].UID != 4096 {
		t.Fatalf("rows=%d last=%d", len(got.Rows), got.Rows[4095].UID)
	}
}

func TestTrafficParserMalformedFramesDiscarded(t *testing.T) {
	var n int
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(trafficSnapshot) { n++ }, nil, nil)
	for _, line := range []string{
		"user_traffic_snap_begin seq=1 count=1 dropped=0", "user_traffic_snap user_id=1 gen=1 up=1 down=1 final=0",
		"user_traffic_snap_begin seq=2 count=1 dropped=0", "user_traffic_snap_end seq=2",
		"user_traffic_snap_begin seq=1 count=0 dropped=0", "user_traffic_snap_abort",
		"user_traffic_snap_begin seq=3 count=1 dropped=0", "user_traffic_snap user_id=1 gen=1 up=2 down=2 final=0",
	} {
		p.parseLine(line)
	}
	if n != 0 {
		t.Fatalf("malformed frames committed: %d", n)
	}
}

func TestTrafficFinalAndGenerationReadd(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	s := &inboundState{tag: "x", epoch: 1, lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{}, byID: map[int64]core.User{}, trafficNotify: make(chan uint64, 8)}
	e.inbounds["x"] = s
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 1, Rows: []trafficSnapshotRow{{UID: 7, Gen: 1, Up: 10, Down: 20, Final: true}}})
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 2, Rows: []trafficSnapshotRow{{UID: 7, Gen: 1, Up: 99, Down: 99, Final: true}}})
	e.commitTraffic("x", 1, trafficSnapshot{Epoch: 1, Seq: 3, Rows: []trafficSnapshotRow{{UID: 7, Gen: 2, Up: 3, Down: 4, Final: true}}})
	got := takePending(s)
	if len(got) != 1 || got[0].Upload != 13 || got[0].Download != 24 {
		t.Fatalf("traffic=%#v", got)
	}
}

func TestPartitionUsersAcceptsSupportedAndRejectsInvalidLimits(t *testing.T) {
	part := PartitionUsers([]core.User{
		{ID: 11, UUID: "a", SpeedLimit: 1},
		{ID: 12, UUID: "b", ConnLimit: 1},
		{ID: 13, UUID: "c", SpeedLimit: -1},
		{ID: 14, UUID: "d", ConnLimit: -2},
	})
	if len(part.Accepted) != 2 || part.Accepted[0].ID != 11 || part.Accepted[1].ID != 12 {
		t.Fatalf("accepted=%#v", part.Accepted)
	}
	if len(part.Rejected) != 2 {
		t.Fatalf("rejected=%#v", part.Rejected)
	}
	err := (&UserLimitsRejectedError{Rejected: part.Rejected}).Error()
	if !strings.Contains(err, "uid=13") || !strings.Contains(err, "speed_limit_negative") || !strings.Contains(err, "uid=14") || !strings.Contains(err, "conn_limit_negative") {
		t.Fatalf("error=%q", err)
	}
}

func TestSnapshotHugeCountsDoNotPanic(t *testing.T) {
	var traffic, online int
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(trafficSnapshot) { traffic++ }, func(onlineSnapshot) { online++ }, nil)
	p.parseLine("user_traffic_snap_begin seq=1 count=18446744073709551615 dropped=0")
	p.parseLine("user_online_begin seq=1 users=1 devices=18446744073709551615")
	p.parseLine("user_traffic_snap_begin seq=2 count=1 dropped=0")
	p.parseLine("user_traffic_snap user_id=1 gen=1 up=1 down=1 final=0")
	p.parseLine("user_traffic_snap_end seq=2")
	p.parseLine("user_online_begin seq=2 users=1 devices=1")
	p.parseLine("user_online user_id=1 device=203.0.113.1 conns=1 source=main")
	p.parseLine("user_online_end seq=2")
	if traffic != 1 || online != 1 {
		t.Fatalf("traffic=%d online=%d", traffic, online)
	}
}

func TestDeadChildDoesNotPreservePreviousInbound(t *testing.T) {
	done := make(chan struct{})
	close(done)
	e := &Engine{inbounds: map[string]*inboundState{}}
	e.inbounds["x"] = &inboundState{process: &childProcess{done: done}}
	err := e.applyConfigError("x", errors.New("bad config"))
	var applyErr *core.ConfigApplyError
	if errors.As(err, &applyErr) && applyErr.PreviousPreserved {
		t.Fatal("dead child was preserved")
	}
	if e.InboundReady("x") == nil {
		t.Fatal("dead child reported ready")
	}
}

func TestSecretsForInboundRedactsRenderedAndCertificateSecrets(t *testing.T) {
	e := &Engine{}
	spec := &TranslatedInbound{ExtraSecrets: []string{"raw-private"}, SecretFiles: []SecretFile{{Content: []byte("obfs-password")}}, Cert: CertSpec{KeyPEM: []byte("self-key")}}
	r := NewRedactor()
	r.SetSecrets(e.secretsForInbound(spec, &ResolvedCert{KeyPEM: []byte("resolved-key")}, []core.User{{UUID: "user-uuid"}}, []string{"derived-psk", "user-uuid:user-uuid"}))
	got := r.Redact("raw-private obfs-password self-key resolved-key user-uuid derived-psk user-uuid:user-uuid")
	for _, secret := range []string{"raw-private", "obfs-password", "self-key", "resolved-key", "user-uuid", "derived-psk"} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked in %q", secret, got)
		}
	}
}

func TestResolveRealityFallbackDomainAndReplaceArg(t *testing.T) {
	e := NewEngine(Options{
		LookupIPv4: func(_ context.Context, host string) ([]net.IP, error) {
			if host == "www.example.com" {
				return []net.IP{net.ParseIP("198.51.100.10")}, nil
			}
			return nil, errors.New("nxdomain")
		},
	})
	got, err := e.resolveRealityFallback(context.Background(), "www.example.com:8443")
	if err != nil || got != "198.51.100.10:8443" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	lit, err := e.resolveRealityFallback(context.Background(), "198.51.100.10:443")
	if err != nil || lit != "198.51.100.10:443" {
		t.Fatalf("lit=%q err=%v", lit, err)
	}
	if _, err := e.resolveRealityFallback(context.Background(), "bad.invalid:443"); err == nil {
		t.Fatal("expected error for unresolved domain")
	}
	args := replaceArgValue([]string{"--tls13-mode", "vless", "--reality-fallback", "www.example.com:8443"}, "--reality-fallback", "198.51.100.10:8443")
	if args[3] != "198.51.100.10:8443" {
		t.Fatalf("args=%v", args)
	}
}

func TestRefreshInboundCertDoesNotReviveDeletedState(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	state := &inboundState{tag: "gone", resolved: &ResolvedCert{Digest: "old"}}
	e.inbounds[state.tag] = state
	delete(e.inbounds, state.tag)
	if err := e.refreshInboundCert(state, "new"); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.inbounds[state.tag]; ok {
		t.Fatal("certificate refresh revived deleted inbound")
	}
}
