package v6core

import (
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestMapAndUnmapUserID(t *testing.T) {
	wire, err := mapUserIDToWire(-1)
	if err != nil || wire != probeWireUID {
		t.Fatalf("mapUserIDToWire(-1)=(%d, %v), want (%d, nil)", wire, err, probeWireUID)
	}
	if got := unmapWireUIDToPanel(wire); got != -1 {
		t.Fatalf("unmapWireUIDToPanel(%d)=%d, want -1", wire, got)
	}
	for _, okID := range []int64{1, 42, math.MaxInt64 - 1} {
		w, err := mapUserIDToWire(okID)
		if err != nil || w != uint64(okID) {
			t.Fatalf("mapUserIDToWire(%d)=(%d, %v)", okID, w, err)
		}
		if got := unmapWireUIDToPanel(w); got != okID {
			t.Fatalf("unmapWireUIDToPanel(%d)=%d, want %d", w, got, okID)
		}
	}
	for _, badID := range []int64{0, -2, -100, math.MinInt64, math.MaxInt64} {
		if _, err := mapUserIDToWire(badID); err == nil {
			t.Fatalf("mapUserIDToWire(%d) unexpectedly succeeded", badID)
		}
	}
}

func TestPartitionUsersReservedProbeUIDAndRejection(t *testing.T) {
	part := PartitionUsers([]core.User{
		{ID: -1, UUID: "probe-uuid", DeviceLimit: 1, SpeedLimit: 128, ConnLimit: 4},
		{ID: 1, UUID: "normal-1"},
		{ID: math.MaxInt64 - 1, UUID: "max-safe"},
		{ID: 0, UUID: "zero"},
		{ID: -2, UUID: "neg-2"},
		{ID: math.MinInt64, UUID: "min-int64"},
		{ID: math.MaxInt64, UUID: "collide-reserved"},
	})
	if len(part.Accepted) != 3 || part.Accepted[0].ID != -1 || part.Accepted[1].ID != 1 || part.Accepted[2].ID != math.MaxInt64-1 {
		t.Fatalf("accepted=%#v", part.Accepted)
	}
	if len(part.Rejected) != 4 {
		t.Fatalf("rejected=%#v", part.Rejected)
	}
	byUID := make(map[int64]string, len(part.Rejected))
	for _, r := range part.Rejected {
		byUID[r.UID] = r.Reason
	}
	if !strings.Contains(byUID[0], "id_non_positive") ||
		!strings.Contains(byUID[-2], "id_non_positive") ||
		!strings.Contains(byUID[math.MinInt64], "id_non_positive") ||
		!strings.Contains(byUID[math.MaxInt64], "id_reserved_collision") {
		t.Fatalf("unexpected rejection reasons: %#v", byUID)
	}
}

func TestRenderUsersFileMapsProbeUIDAndRejectsCollisions(t *testing.T) {
	spec := &TranslatedInbound{UsersProto: UsersProtoVLESS}
	users := []core.User{
		{ID: 2, UUID: "550e8400-e29b-41d4-a716-446655440002"},
		{ID: -1, UUID: "550e8400-e29b-41d4-a716-446655440001", DeviceLimit: 2, SpeedLimit: 512, ConnLimit: 6},
	}
	raw, secrets, err := RenderUsersFile(spec, users)
	if err != nil {
		t.Fatalf("RenderUsersFile failed: %v", err)
	}
	text := string(raw)
	wireStr := strconv.FormatUint(probeWireUID, 10)
	if strings.Contains(text, "\t-1\t") {
		t.Fatalf("raw panel uid -1 leaked into users.tab: %q", text)
	}
	wantUser := fmt.Sprintf("user\t%s\tuuid\t550e8400-e29b-41d4-a716-446655440001\n", wireStr)
	wantNormal := "user\t2\tuuid\t550e8400-e29b-41d4-a716-446655440002\n"
	wantLimits := fmt.Sprintf("limit\t%s\tdevices\t2\nlimit\t%s\tspeed_kbps\t512\nlimit\t%s\tconns\t6\n", wireStr, wireStr, wireStr)
	if !strings.Contains(text, wantNormal+wantUser) || !strings.HasSuffix(text, wantLimits) {
		t.Fatalf("unexpected users.tab:\n%s", text)
	}
	if len(secrets) != 2 {
		t.Fatalf("secrets=%v", secrets)
	}

	// 校验严格拒绝 uid=0、uid<=-2、与保留 ID 碰撞的 uid=math.MaxInt64，以及重复 uid=-1。
	for _, tc := range []struct {
		name  string
		users []core.User
	}{
		{name: "zero", users: []core.User{{ID: 0, UUID: "zero"}}},
		{name: "neg2", users: []core.User{{ID: -2, UUID: "neg2"}}},
		{name: "min_int64", users: []core.User{{ID: math.MinInt64, UUID: "min"}}},
		{name: "reserved_collision_alone", users: []core.User{{ID: math.MaxInt64, UUID: "max"}}},
		{name: "reserved_collision_with_probe", users: []core.User{{ID: -1, UUID: "probe"}, {ID: math.MaxInt64, UUID: "max"}}},
		{name: "duplicate_probe", users: []core.User{{ID: -1, UUID: "probe-a"}, {ID: -1, UUID: "probe-b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := RenderUsersFile(spec, tc.users); err == nil {
				t.Fatalf("case %s: expected error, got nil", tc.name)
			}
		})
	}
}

func TestRenderUsersFileMapsProbeUIDAcrossProtocols(t *testing.T) {
	// Juicity 复用 TUIC 的 users.tab 格式；其余协议逐一覆盖链路实际支持的名单格式。
	cases := []UsersProto{
		UsersProtoSS2022AES,
		UsersProtoSSClassicAES128,
		UsersProtoVLESS,
		UsersProtoTrojan,
		UsersProtoAnyTLS,
		UsersProtoHysteria2,
		UsersProtoHY3,
		UsersProtoTUIC,
		UsersProtoFless,
		UsersProtoFraw,
		UsersProtoNaive,
		UsersProtoMieru,
		UsersProtoTsubasa,
	}
	for _, proto := range cases {
		t.Run(string(proto), func(t *testing.T) {
			spec := &TranslatedInbound{UsersProto: proto}
			if proto == UsersProtoSS2022AES {
				spec.SS2022KeyLen = 16
				spec.SS2022ServerB64 = "AAAAAAAAAAAAAAAAAAAAAA=="
			}
			users := []core.User{{ID: -1, UUID: "probe-user"}}
			raw, _, err := RenderUsersFile(spec, users)
			if err != nil {
				t.Fatalf("RenderUsersFile(%s) failed: %v", proto, err)
			}
			text := string(raw)
			if strings.Contains(text, "\t-1\t") || !strings.Contains(text, "\t"+strconv.FormatUint(probeWireUID, 10)+"\t") {
				t.Fatalf("%s users.tab did not map uid=-1: %q", proto, text)
			}
		})
	}
}

func TestTrafficAndOnlineUnmapProbeUIDAndRejectZero(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	st := &inboundState{
		tag: "probe-in", epoch: 1, workerDecision: WorkerDecision{Effective: 1},
		lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{},
		byID:          map[int64]core.User{-1: {ID: -1, UUID: "probe-uuid"}, 7: {ID: 7, UUID: "u7"}},
		online:        map[int64][]string{},
		trafficNotify: make(chan uint64, 8), onlineNotify: make(chan uint64, 8),
	}
	e.inbounds["probe-in"] = st

	p := newStderrParser(
		1,
		noopRedactor{},
		slog.New(slog.DiscardHandler),
		func(s trafficSnapshot) { e.commitTraffic("probe-in", 1, s) },
		func(s onlineSnapshot) { e.commitOnline("probe-in", 1, s) },
		nil,
	)

	// 合法帧：保留 ID 逆映射回 -1，并保留普通用户 7。
	for _, line := range []string{
		"user_traffic_snap_begin seq=1 count=2 dropped=0",
		fmt.Sprintf("user_traffic_snap user_id=%d gen=1 up=100 down=200 final=0", probeWireUID),
		"user_traffic_snap user_id=7 gen=1 up=30 down=40 final=0",
		"user_traffic_snap_end seq=1",
		"user_traffic_snap_begin seq=2 count=1 dropped=0",
		fmt.Sprintf("user_traffic_snap user_id=%d gen=1 up=150 down=260 final=1", probeWireUID),
		"user_traffic_snap_end seq=2",
		"user_online_begin seq=1 users=2 devices=3",
		fmt.Sprintf("user_online user_id=%d device=198.51.100.1 conns=1 source=main", probeWireUID),
		fmt.Sprintf("user_online user_id=%d device=198.51.100.2 conns=2 source=main", probeWireUID),
		"user_online user_id=7 device=203.0.113.7 conns=1 source=main",
		"user_online_end seq=1",
	} {
		p.parseLine(line)
	}
	gotTraffic := takePending(st)
	if len(gotTraffic) != 2 ||
		gotTraffic[0].ID != -1 || gotTraffic[0].Upload != 150 || gotTraffic[0].Download != 260 ||
		gotTraffic[1].ID != 7 || gotTraffic[1].Upload != 30 || gotTraffic[1].Download != 40 {
		t.Fatalf("traffic=%#v", gotTraffic)
	}
	gotOnline := e.OnlineIPs("probe-in")
	if !slices.Equal(gotOnline[-1], []string{"198.51.100.1", "198.51.100.2"}) || !slices.Equal(gotOnline[7], []string{"203.0.113.7"}) {
		t.Fatalf("online=%#v", gotOnline)
	}

	// 严格拒绝 user_id=0、负数与超界值；丢弃后不得污染流量或在线表。
	discardBefore := p.discarded.Load()
	for _, badLine := range []string{
		"user_traffic_snap_begin seq=3 count=1 dropped=0",
		"user_traffic_snap user_id=0 gen=1 up=10 down=20 final=0",
		"user_traffic_snap_end seq=3",
		"user_traffic_snap_begin seq=4 count=1 dropped=0",
		"user_traffic_snap user_id=-1 gen=1 up=10 down=20 final=0",
		"user_traffic_snap_end seq=4",
		"user_online_begin seq=2 users=1 devices=1",
		"user_online user_id=0 device=198.51.100.9 conns=1 source=main",
		"user_online_end seq=2",
		"user_online_begin seq=3 users=1 devices=1",
		"user_online user_id=-2 device=198.51.100.9 conns=1 source=main",
		"user_online_end seq=3",
		"user_online_begin seq=4 users=1 devices=1",
		fmt.Sprintf("user_online user_id=%d device=198.51.100.9 conns=1 source=main", uint64(math.MaxInt64)+1),
		"user_online_end seq=4",
	} {
		p.parseLine(badLine)
	}
	if p.discarded.Load() != discardBefore+5 {
		t.Fatalf("discarded delta=%d, want 5", p.discarded.Load()-discardBefore)
	}
	if len(takePending(st)) != 0 {
		t.Fatal("invalid traffic lines unexpectedly accounted")
	}
	if _, ok := e.OnlineIPs("probe-in")[0]; ok {
		t.Fatal("uid=0 unexpectedly appeared in online map")
	}

	// 防御直接调用 commitTraffic / mergeOnlineSnapshot 的非法 UID 与保留 ID 逆映射。
	e.commitTraffic("probe-in", 1, trafficSnapshot{
		Epoch: 1,
		Seq:   5,
		Rows: []trafficSnapshotRow{
			{UID: 0, Gen: 1, Up: 10, Down: 10},
			{UID: uint64(math.MaxInt64) + 1, Gen: 1, Up: 10, Down: 10},
		},
	})
	if len(takePending(st)) != 0 {
		t.Fatal("commitTraffic unexpectedly accepted invalid uid")
	}

	dst := map[int64]map[string]struct{}{}
	mergeOnlineSnapshot(dst, []onlineSnapshotRow{
		{UID: 0, Device: "bad-0"},
		{UID: -2, Device: "bad-neg2"},
		{UID: int64(probeWireUID), Device: "probe-wire"},
		{UID: -1, Device: "probe-panel"},
	})
	if len(dst) != 1 || len(dst[-1]) != 2 {
		t.Fatalf("mergeOnlineSnapshot dst=%#v", dst)
	}
}

func TestMultiWorkerTrafficUnmapProbeUID(t *testing.T) {
	e := &Engine{logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{}}
	st := &inboundState{
		tag: "mc-probe", epoch: 1, workerDecision: WorkerDecision{Effective: 2},
		lastSeen: map[uint64]seenTraffic{}, ended: map[uint64]uint64{}, pending: map[uint64]core.UserTraffic{},
		byID:          map[int64]core.User{-1: {ID: -1, UUID: "probe-uuid"}},
		online:        map[int64][]string{},
		trafficNotify: make(chan uint64, 8), onlineNotify: make(chan uint64, 8),
	}
	e.inbounds["mc-probe"] = st
	p := newStderrParserWithWorkers(
		1,
		noopRedactor{},
		slog.New(slog.DiscardHandler),
		func(s trafficSnapshot) { e.commitTraffic("mc-probe", 1, s) },
		func(s onlineSnapshot) { e.commitOnline("mc-probe", 1, s) },
		nil,
		true,
	)
	for _, line := range []string{
		"user_traffic_snap_begin seq=1 count=1 dropped=0 worker=0",
		fmt.Sprintf("user_traffic_snap user_id=%d gen=1 up=100 down=200 final=0", probeWireUID),
		"user_traffic_snap_end seq=1",
		"user_traffic_snap_begin seq=1 count=1 dropped=0 worker=1",
		fmt.Sprintf("user_traffic_snap user_id=%d gen=1 up=50 down=80 final=0", probeWireUID),
		"user_traffic_snap_end seq=1",
		"user_online_begin seq=1 users=1 devices=1 worker=0",
		fmt.Sprintf("user_online user_id=%d device=198.51.100.1 conns=1 source=main", probeWireUID),
		"user_online_end seq=1",
		"user_online_begin seq=1 users=1 devices=1 worker=1",
		fmt.Sprintf("user_online user_id=%d device=198.51.100.2 conns=1 source=main", probeWireUID),
		"user_online_end seq=1",
	} {
		p.parseLine(line)
	}
	gotTraffic := takePending(st)
	if len(gotTraffic) != 1 || gotTraffic[0].ID != -1 || gotTraffic[0].Upload != 150 || gotTraffic[0].Download != 280 {
		t.Fatalf("multi-worker traffic=%#v", gotTraffic)
	}
	gotOnline := e.OnlineIPs("mc-probe")[-1]
	if !slices.Equal(gotOnline, []string{"198.51.100.1", "198.51.100.2"}) {
		t.Fatalf("multi-worker online=%v", gotOnline)
	}
}
