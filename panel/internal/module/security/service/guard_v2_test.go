package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func TestGuardV2ClearsOwnExitAndIsolatedBlacklistForActiveUser(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var fetches []V2FetchObs
	// 26 次走自家不同国家出口，5 次走公开高共用出口，1 次历史黑名单，6 次干净直连
	for i := 0; i < 26; i++ {
		c := "SG"
		if i%2 == 0 {
			c = "GB"
		}
		fetches = append(fetches, V2FetchObs{
			At:     now.Add(-time.Duration(i*2) * time.Hour),
			IPKey:  "IP-own-" + string(rune('a'+i%3)),
			NetKey: "NET-own",
			UA:     "clash-verge/v2.5.10",
			Family: "clash",
			Result: "ok",
			Own:    true,
			Class:  ipintel.Class{Kind: ipintel.KindUnknown, Country: c, ASN: uint32(38000 + i%3)},
		})
	}
	fetches = append(fetches, V2FetchObs{
		At: now.Add(-18 * 24 * time.Hour), IPKey: "IP-blk-once", NetKey: "NET-blk",
		UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok", Blacklist: true,
	})
	for i := 0; i < 6; i++ {
		fetches = append(fetches, V2FetchObs{
			At: now.Add(-time.Duration(i) * time.Hour), IPKey: "IP-home-" + string(rune('1'+i%2)),
			NetKey: "NET-home-" + string(rune('1'+i%2)), UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok",
			Class: ipintel.Class{Kind: ipintel.KindISP, Confidence: ipintel.ConfMedium, Domestic: true, Country: "CN", ASN: 4134},
		})
	}

	v := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-normal-proxy-heavy",
		Fetches:   fetches,
		Usage: V2UsageStats{
			Total30dGB: 128.0, Recent7dGB: 42.5, ActiveDays: 28, Recent7dActiveDays: 7, HasActiveSub: true,
		},
		Node: V2NodeAccessSummary{
			TotalEvents: 3500, CleanResMobNets: 3, MaxResMobNetsPerDay: 2, DomesticProvinces: 1,
			Provinces: []string{"江西省"}, NonCheckCount: 150, ScannerSuppressedCount: 1,
		},
	}, DefaultV2Config())

	if v.Disposition != V2DispositionNone || v.CompatVerdict != "" {
		t.Fatalf("重度正常挂自有出口用户不应再误判：got=%s compat=%s (%+v)", v.Disposition, v.CompatVerdict, v.Scores)
	}
	if !v.Evidence.RealUsageDamped || v.Evidence.ExcludedOwnFetches != 26 || !v.Evidence.ScannerSuppressedShared {
		t.Fatalf("证据链剔除与阻尼状态不正确：%+v", v.Evidence)
	}
}

func TestGuardV2CatchesInsiderIntelAndCrossAccountCloudCluster(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	uExactIntel := V2AccountInput{
		AccountID: "U-intel",
		Fetches: []V2FetchObs{
			{At: now.Add(-3 * time.Hour), IPKey: "IP-risk-1", NetKey: "NET-risk-1", UA: "Clash.Meta/v2.0", Family: "clash", Result: "ok", InsiderSrc: true},
			{At: now.Add(-2 * time.Hour), IPKey: "IP-risk-1", NetKey: "NET-risk-1", UA: "Clash.Meta/v2.0", Family: "clash", Result: "ok", InsiderSrc: true},
		},
		Usage: V2UsageStats{Total30dGB: 0, HasActiveSub: true},
	}
	// 双号同一云厂商 v6 段 + curl：一个号只拉 4 次仍须联动识破
	uClusterA := V2AccountInput{
		AccountID: "U-cluster-a",
		Fetches: []V2FetchObs{
			{At: now.Add(-48 * time.Hour), IPKey: "IP-aws-v6-1", NetKey: "NET-aws-48", IsV6: true, UA: "curl/8.5.0", Family: "other", Result: "ok", Class: ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium, Country: "SG"}},
			{At: now.Add(-47 * time.Hour), IPKey: "IP-aws-v6-2", NetKey: "NET-aws-48", IsV6: true, UA: "ClashforWindows/0.20", Family: "clash", Result: "ok"},
		},
		Usage: V2UsageStats{Total30dGB: 0, HasActiveSub: true},
	}
	uClusterB := V2AccountInput{
		AccountID: "U-cluster-b",
		Fetches: []V2FetchObs{
			{At: now.Add(-48 * time.Hour), IPKey: "IP-aws-v6-3", NetKey: "NET-aws-48", IsV6: true, UA: "curl/8.5.0", Family: "other", Result: "ok", InsiderSrc: true, Class: ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium, Country: "SG"}},
			{At: now.Add(-46 * time.Hour), IPKey: "IP-aws-v6-3", NetKey: "NET-aws-48", IsV6: true, UA: "curl/8.5.0", Family: "other", Result: "ok", InsiderSrc: true},
		},
		Usage: V2UsageStats{Total30dGB: 0.006, HasActiveSub: true},
	}

	res := EvalBatchV2(now, []V2AccountInput{uExactIntel, uClusterA, uClusterB}, DefaultV2Config())
	for _, r := range res {
		if r.Disposition != V2DispositionInsiderCandidate || !r.Strong {
			t.Fatalf("账号 %s 应判为高置信内鬼：got=%s scores=%+v atoms=%+v", r.AccountID, r.Disposition, r.Scores, r.Atoms)
		}
	}
	if len(res[1].Evidence.CloudClusterPeers) != 1 || res[1].Evidence.CloudClusterPeers[0] != "U-cluster-b" {
		t.Fatalf("跨账号云段集群应联动出关联同行：%v", res[1].Evidence.CloudClusterPeers)
	}
}

func TestGuardV2AdversarialPatchesR1AB_OwnZeroUseAndDay1Burst(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// R1-A: 全部走 Own 节点拉取 30 次但 0 真实流量 -> 进 WatchGroup 验证；而同为 Own 拉取但有 36GB 正常使用的用户不误判
	var ownFetches []V2FetchObs
	for i := 0; i < 30; i++ {
		ownFetches = append(ownFetches, V2FetchObs{
			At: now.Add(-time.Duration(i*3) * time.Hour), IPKey: "IP-own-relay", NetKey: "NET-own", UA: "clash.meta", Family: "clash", Result: "ok", Own: true,
		})
	}
	ownZero := EvalAccountV2(now, V2AccountInput{AccountID: "U-own-zero", Fetches: ownFetches, Usage: V2UsageStats{Total30dGB: 0, HasActiveSub: true}}, DefaultV2Config())
	if ownZero.Disposition != V2DispositionWatchGroup {
		t.Fatalf("R1-A 补丁：自有出口洗白零流量应进观察组，得到 %s (%+v)", ownZero.Disposition, ownZero.Scores)
	}
	ownReal := EvalAccountV2(now, V2AccountInput{AccountID: "U-own-real", Fetches: ownFetches, Usage: V2UsageStats{Total30dGB: 36.8, Recent7dGB: 10.2, ActiveDays: 15, HasActiveSub: true}, Node: V2NodeAccessSummary{TotalEvents: 500, CleanResMobNets: 1, NonCheckCount: 100}}, DefaultV2Config())
	if ownReal.Disposition != V2DispositionNone {
		t.Fatalf("正常挂自有出口大流量用户必须放行，得到 %s (%+v)", ownReal.Disposition, ownReal.Scores)
	}

	// R1-B: 首日刷 2.5GB 流量后 7 天 0 流量继续用脚本/多源抓取 -> 逃不过 stale_usage_pull 与 RealUsageDamping 拒绝豁免
	var burstFetches []V2FetchObs
	for i := 0; i < 12; i++ {
		burstFetches = append(burstFetches, V2FetchObs{
			At: now.Add(-time.Duration(i*8) * time.Hour), IPKey: "IP-vps-" + string(rune('a'+i%3)), NetKey: "NET-vps-" + string(rune('a'+i%3)), UA: "clash-verge/v2.5", Family: "clash", Result: "ok",
		})
	}
	day1Burst := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-day1-burst",
		Fetches:   burstFetches,
		Usage:     V2UsageStats{Total30dGB: 2.5, Recent7dGB: 0.01, ActiveDays: 1, HasActiveSub: true},
	}, DefaultV2Config())
	if day1Burst.Evidence.RealUsageDamped || day1Burst.Scores.Leak < 40 {
		t.Fatalf("R1-B 补丁：首日注水用户不应获真实使用阻尼且应保留泄露疑点：damped=%v scores=%+v", day1Burst.Evidence.RealUsageDamped, day1Burst.Scores)
	}
}

func TestGuardV2SeparatesFamilyCoUseFromResellerAndDedicatedScanner(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// 家庭合用（2省3网段，少量设备，持续 40GB）
	var famFetches []V2FetchObs
	for i := 0; i < 6; i++ {
		famFetches = append(famFetches, V2FetchObs{
			At: now.Add(-time.Duration(i*2) * time.Hour), IPKey: "IP-res-" + string(rune('a'+i%3)), NetKey: "NET-res-" + string(rune('a'+i%3)),
			UA: "clash-verge/v2.5", Family: "clash", Result: "ok", Class: ipintel.Class{Kind: ipintel.KindISP, Domestic: true, Country: "CN", ASN: uint32(4134 + i%2)},
		})
	}
	family := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-family", Fetches: famFetches,
		Usage: V2UsageStats{Total30dGB: 40, Recent7dGB: 12, ActiveDays: 20, HasActiveSub: true},
		Node:  V2NodeAccessSummary{TotalEvents: 500, CleanResMobNets: 3, MaxResMobNetsPerDay: 2, DomesticProvinces: 2, Provinces: []string{"广东省", "广西壮族自治区"}, NonCheckCount: 200},
	}, DefaultV2Config())
	if family.Disposition == V2DispositionResellAction || family.Disposition == V2DispositionInsiderCandidate {
		t.Fatalf("普通家庭双省合用不应判重处置，得到 %s (%+v)", family.Disposition, family.Scores)
	}

	// 商业倒卖（单日 11 个干净网段跨 5 个 AS + 节点同日 6 个跨 4 省家宽网段）
	var resellFetches []V2FetchObs
	for i := 0; i < 11; i++ {
		resellFetches = append(resellFetches, V2FetchObs{
			At: now.Add(-time.Duration(i*20) * time.Minute), IPKey: "IP-buy-" + string(rune('a'+i)), NetKey: "NET-buy-" + string(rune('a'+i)),
			UA: "clash-verge/v2.5", Family: "clash", Result: "ok", Class: ipintel.Class{Kind: ipintel.KindISP, Domestic: true, Country: "CN", ASN: uint32(100 + i%5)},
		})
	}
	reseller := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-reseller", Fetches: resellFetches,
		Usage: V2UsageStats{Total30dGB: 120, Recent7dGB: 8, ActiveDays: 3, HasActiveSub: true}, // 低连续天/突然多点并发
		Node:  V2NodeAccessSummary{TotalEvents: 1000, CleanResMobNets: 8, MaxResMobNetsPerDay: 6, DomesticProvinces: 4, Provinces: []string{"北京市", "上海市", "广东省", "四川省"}, NonCheckCount: 500},
	}, DefaultV2Config())
	if reseller.Disposition != V2DispositionResellAction || !reseller.Strong {
		t.Fatalf("跨4省多终端商业倒卖应触发高置信倒卖处置，得到 %s (%+v)", reseller.Disposition, reseller.Scores)
	}

	// 独占节点扫描源触发 abuse_block
	scanner := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-scanner",
		Usage:     V2UsageStats{Total30dGB: 0.01, HasActiveSub: true},
		Node:      V2NodeAccessSummary{DedicatedScannerEvents: 8},
	}, DefaultV2Config())
	if scanner.Disposition != V2DispositionAbuseBlock || !scanner.Strong {
		t.Fatalf("独占节点扫描应进 abuse_block，得到 %s (%+v)", scanner.Disposition, scanner.Scores)
	}
}

func TestLegacyRulesExcludeOwnAndMediumDCCrossCountryAndCheckOwnExit(t *testing.T) {
	// 验证 evalAccount 与 check 实时路径对自有出口及 Medium DC 的误杀修复
	now := t0.Add(24 * time.Hour)
	midDC := ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium, Country: "SG", ASN: 63150}
	var mixed []obs
	for i := 0; i < 4; i++ {
		at := t0.Add(time.Duration(i*30) * time.Minute)
		mixed = append(mixed,
			obs{at: at, ip: "203.0.113.10", ua: "Nextin/1.4.2", family: "clash", ok: true, own: false, class: res("CN", 4134)},
			obs{at: at.Add(2 * time.Minute), ip: "198.51.100.20", ua: "Nextin/1.4.2", family: "clash", ok: true, own: true, class: midDC},
		)
	}
	hits := evalAccount(acctInput{obs: mixed}, map[string]int{"198.51.100.20": 80, "203.0.113.10": 1}, now)
	if hasRule(hits, RuleCrossCountry) || hasRule(hits, RuleSharedIP) || hasRule(hits, RuleUAAnomaly) {
		t.Fatalf("自有/中把握机房及合法 Nextin 客户端不应触发跨国/共享IP/异常UA：%v", hits)
	}

	// 实时路径：snap.ownIPs 里的地址不写进 Redis HLL、也不扣机房分
	mr := miniredis.RunT(t)
	s := New(nil, nil, nil)
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	s.UseIPClass(fakeClass{ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh}})
	snap := buildSnapshot(model.Settings{Mode: ModeEnforce, BlockDatacenter: true, ScoreBlock: 80}, nil)
	snap.ownIPs.add("203.0.113.99/32")
	snap.ownIPs.seal()
	s.snap.Store(snap)
	if got := s.Check(context.Background(), ScopeSubscription, "203.0.113.99", "curl/8", "tok-own-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("自家出口在实时风控下不应被机房或评分误拦：got=%s", got)
	}
	if len(mr.Keys()) != 0 {
		t.Fatalf("自家出口不应写入令牌 HLL：%v", mr.Keys())
	}
}
