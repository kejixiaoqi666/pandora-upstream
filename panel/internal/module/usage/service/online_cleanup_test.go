package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/usage/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

type stubSourceClassifier struct {
	own          map[netip.Addr]bool
	classes      map[netip.Addr]ipintel.Class
	ownCalls     int
	ownLastBatch int
	classCalls   int
}

func (s *stubSourceClassifier) OwnAddrs(_ context.Context, addrs []netip.Addr) (map[netip.Addr]bool, error) {
	s.ownCalls++
	s.ownLastBatch = len(addrs)
	out := make(map[netip.Addr]bool, len(addrs))
	for _, a := range addrs {
		if s.own[a] {
			out[a] = true
		}
	}
	return out, nil
}

func (s *stubSourceClassifier) ClassifySource(_ context.Context, addr netip.Addr) ipintel.Class {
	s.classCalls++
	return s.classes[addr]
}

func TestClassifyOnlineSource(t *testing.T) {
	ip := netip.MustParseAddr("198.51.100.10")
	cases := []struct {
		name       string
		own        bool
		sharedSubs int
		class      ipintel.Class
		want       string
	}{
		{
			name:       "own overrides high sharedSubs and datacenter",
			own:        true,
			sharedSubs: 35,
			class:      ipintel.Class{Kind: ipintel.KindDatacenter},
			want:       SourceKindOwn,
		},
		{
			name:       "sharedSubs >= 20 and not own becomes relay",
			own:        false,
			sharedSubs: 20,
			class:      ipintel.Class{Kind: ipintel.KindDatacenter},
			want:       SourceKindRelay,
		},
		{
			name:       "datacenter below relay threshold",
			own:        false,
			sharedSubs: 19,
			class:      ipintel.Class{Kind: ipintel.KindDatacenter},
			want:       SourceKindDatacenter,
		},
		{
			name:       "tor classified as datacenter",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.KindTor},
			want:       SourceKindDatacenter,
		},
		{
			name:       "scanner classified as datacenter",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.KindScanner},
			want:       SourceKindDatacenter,
		},
		{
			name:       "mobile classified as res_mob",
			sharedSubs: 2,
			class:      ipintel.Class{Kind: ipintel.KindMobile},
			want:       SourceKindResMob,
		},
		{
			name:       "explicit residential kind classified as res_mob",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.Kind("residential")},
			want:       SourceKindResMob,
		},
		{
			name:       "domestic ISP classified as res_mob",
			sharedSubs: 3,
			class:      ipintel.Class{Kind: ipintel.KindISP, Domestic: true},
			want:       SourceKindResMob,
		},
		{
			name:       "geo residential ISP classified as res_mob",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.KindISP, Domestic: false, Evidence: []string{"geo:residential"}},
			want:       SourceKindResMob,
		},
		{
			name:       "overseas generic ISP without residential evidence stays unknown",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.KindISP, Domestic: false},
			want:       SourceKindUnknown,
		},
		{
			name:       "education and unknown stay unknown",
			sharedSubs: 1,
			class:      ipintel.Class{Kind: ipintel.KindEducation},
			want:       SourceKindUnknown,
		},
	}
	for _, tc := range cases {
		if got := ClassifyOnlineSource(ip, tc.own, tc.sharedSubs, tc.class); got != tc.want {
			t.Errorf("%s: ClassifyOnlineSource = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestNATSameExitSingleDevice(t *testing.T) {
	nodeID, subID := tid(1), tid(10)
	// 同一家庭宽带 NAT 出口（含 4in6 映射写法）与同一家庭 IPv6 /64 下的多台终端隐私地址：各只计 1 个设备键。
	rows := classifyAliveRows(context.Background(), []OnlineEntry{
		{
			NodeID: nodeID,
			UID:    1,
			IPs: []netip.Addr{
				netip.MustParseAddr("203.0.113.42"),
				netip.MustParseAddr("::ffff:203.0.113.42"),
				netip.MustParseAddr("203.0.113.42"),
			},
		},
	}, map[int64]uuid.UUID{1: subID}, testSHA256MAC, nil)
	if len(rows) != 1 {
		t.Fatalf("同 NAT 出口多终端应归并为 1 条设备键，得 %d: %+v", len(rows), rows)
	}
	v6Rows := classifyAliveRows(context.Background(), []OnlineEntry{
		{
			NodeID: nodeID,
			UID:    1,
			IPs: []netip.Addr{
				netip.MustParseAddr("2001:db8:100:200::11"),
				netip.MustParseAddr("2001:db8:100:200:dead:beef:cafe:1234"),
				netip.MustParseAddr("2001:db8:100:200::99%eth0"),
			},
		},
	}, map[int64]uuid.UUID{1: subID}, testSHA256MAC, nil)
	if len(v6Rows) != 1 {
		t.Fatalf("同 /64 子网多隐私地址应归并为 1 条设备键，得 %d: %+v", len(v6Rows), v6Rows)
	}
}

func TestClassifyAliveRowsBatchAndNilFallback(t *testing.T) {
	nodeID := tid(1)
	ownIP := netip.MustParseAddr("192.0.2.1")
	relayIP := netip.MustParseAddr("203.0.113.200")
	dcIP := netip.MustParseAddr("198.51.100.50")
	homeIP := netip.MustParseAddr("198.51.100.88")

	subs := map[int64]uuid.UUID{}
	var entries []OnlineEntry
	for uid := int64(1); uid <= 20; uid++ {
		subs[uid] = tid(int(uid) + 10)
		ips := []netip.Addr{relayIP}
		if uid == 1 {
			ips = append(ips, ownIP, netip.MustParseAddr("::ffff:192.0.2.1"), dcIP, homeIP)
		}
		entries = append(entries, OnlineEntry{NodeID: nodeID, UID: uid, IPs: ips})
	}

	cl := &stubSourceClassifier{
		own: map[netip.Addr]bool{ownIP: true},
		classes: map[netip.Addr]ipintel.Class{
			relayIP: {Kind: ipintel.KindDatacenter},
			dcIP:    {Kind: ipintel.KindDatacenter},
			homeIP:  {Kind: ipintel.KindISP, Domestic: true},
		},
	}
	rows := classifyAliveRows(context.Background(), entries, subs, testSHA256MAC, cl)
	if cl.ownCalls != 1 || cl.ownLastBatch != 4 || cl.classCalls != 4 {
		t.Fatalf("应批量调 1 次 OwnAddrs 且仅对 4 个去重 IP 调 ClassifySource：ownCalls=%d batch=%d classCalls=%d",
			cl.ownCalls, cl.ownLastBatch, cl.classCalls)
	}

	wantKindByHash := map[string]string{
		testDeviceHash(ownIP):   SourceKindOwn,
		testDeviceHash(relayIP): SourceKindRelay,
		testDeviceHash(dcIP):    SourceKindDatacenter,
		testDeviceHash(homeIP):  SourceKindResMob,
	}
	checked := 0
	for _, r := range rows {
		if r.SubscriptionID != subs[1] {
			if r.SourceKind != SourceKindRelay {
				t.Fatalf("共用出口应标为 relay，得 %+v", r)
			}
			continue
		}
		checked++
		if want := wantKindByHash[r.IPHash]; r.SourceKind != want {
			t.Fatalf("hash %s kind=%q, want %q", r.IPHash, r.SourceKind, want)
		}
	}
	if checked != 4 {
		t.Fatalf("uid=1 应有 4 条去重来源，得 %d", checked)
	}

	// classifier == nil 回退：>=20 仍判 relay，其余 unknown。
	fallbackRows := classifyAliveRows(context.Background(), entries, subs, testSHA256MAC, nil)
	for _, r := range fallbackRows {
		want := SourceKindUnknown
		if r.IPHash == testDeviceHash(relayIP) {
			want = SourceKindRelay
		}
		if r.SourceKind != want {
			t.Fatalf("无分类器回退：hash %s kind=%q, want %q", r.IPHash, r.SourceKind, want)
		}
	}
}

func TestMergeDisconnectFloors(t *testing.T) {
	subOfflineLease := tid(1) // 已掉线，但 5 分钟断连租约仍在生效
	subHigherLive := tid(2)   // 实时设备数比租约 floor 更高
	subLowerLive := tid(3)    // 实时设备数回落但租约仍在生效
	subBelowMin := tid(4)     // floor <= minCount 不应并入

	live := map[uuid.UUID]int{
		subHigherLive: 8,
		subLowerLive:  3,
	}
	floors := map[uuid.UUID]int{
		subOfflineLease: 5,
		subHigherLive:   5,
		subLowerLive:    6,
		subBelowMin:     2,
	}
	got := mergeDisconnectFloors(live, floors, 2)
	if got[subOfflineLease] != 5 || got[subHigherLive] != 8 || got[subLowerLive] != 6 {
		t.Fatalf("断连租约合并有误：%+v", got)
	}
	if _, exists := got[subBelowMin]; exists {
		t.Fatalf("floor <= minCount 不应并入：%+v", got)
	}
}

func TestScannerLinksSuppressOwnAndShared(t *testing.T) {
	ownIP := netip.MustParseAddr("192.0.2.10")
	sharedIP := netip.MustParseAddr("203.0.113.55")
	dedicatedLow := netip.MustParseAddr("198.51.100.71")
	dedicatedHigh := netip.MustParseAddr("198.51.100.72")

	cl := &stubSourceClassifier{own: map[netip.Addr]bool{ownIP: true}}
	seen := time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC)
	srcs := []ScannerSource{
		{Source: ownIP.String(), Events: 99, Scenarios: []int{9}, LastSeen: seen},
		{Source: sharedIP.String(), Events: 50, Scenarios: []int{11}, LastSeen: seen},
		{Source: dedicatedLow.String(), Events: 6, Scenarios: []int{11}, LastSeen: seen},
		{Source: dedicatedHigh.String(), Events: 18, Scenarios: []int{12}, LastSeen: seen},
	}

	hashFn := func(a netip.Addr) (string, error) { return testDeviceHash(a), nil }
	bySource, hashes, err := prepareScannerHashes(context.Background(), srcs, hashFn, cl)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := bySource[testDeviceHash(ownIP)]; exists || len(hashes) != 3 {
		t.Fatalf("自家出口扫描源应被剔除：hashes=%v bySource=%+v", hashes, bySource)
	}

	sub1, sub2, sub3, subBad := tid(11), tid(12), tid(13), tid(99)
	holders := []repo.UsageHolder{
		// 3 个正常付费订阅共用同一中转出口 IP
		{SubscriptionID: sub1, IPHash: testDeviceHash(sharedIP), Hits: 3},
		{SubscriptionID: sub2, IPHash: testDeviceHash(sharedIP), Hits: 2},
		{SubscriptionID: sub3, IPHash: testDeviceHash(sharedIP), Hits: 5},
		// 独享扫描源只关联到真实异常订阅，且保留事件数更高的那条
		{SubscriptionID: subBad, IPHash: testDeviceHash(dedicatedLow), Hits: 1},
		{SubscriptionID: subBad, IPHash: testDeviceHash(dedicatedHigh), Hits: 2},
	}
	out := RuleFacts{Scanner: map[uuid.UUID]ScannerLink{}}
	applyScannerHolders(holders, bySource, &out)

	if out.SuppressedShared != 1 {
		t.Fatalf("应整组抑制 1 个共用扫描出口，SuppressedShared=%d", out.SuppressedShared)
	}
	for _, innocent := range []uuid.UUID{sub1, sub2, sub3} {
		if link, framed := out.Scanner[innocent]; framed {
			t.Fatalf("共用出口正常订阅 %s 不应被栽赃扫描关联：%+v", innocent, link)
		}
	}
	link, ok := out.Scanner[subBad]
	if !ok || link.Events != 18 || len(link.Scenarios) != 1 || link.Scenarios[0] != 12 {
		t.Fatalf("独享扫描源应保留最高事件记录：%+v", out.Scanner)
	}
}

func testSHA256MAC(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func testDeviceHash(a netip.Addr) string {
	return hex.EncodeToString(testSHA256MAC([]byte(DeviceKey(a))))
}
