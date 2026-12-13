package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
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
	if v.Evidence.BlacklistHits != 1 || v.ArchiveOnlyNote == "" {
		t.Fatalf("大流量用户偶发黑名单必须只留档、不弹窗不处置：hits=%d note=%q", v.Evidence.BlacklistHits, v.ArchiveOnlyNote)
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
	if ownZero.Disposition != V2DispositionWatchGroup || !ownZero.ManualReviewRequired {
		t.Fatalf("R1-A 补丁：自有出口洗白零流量应进人工审核清单（watch_group 候补），得到 %s review=%v (%+v)", ownZero.Disposition, ownZero.ManualReviewRequired, ownZero.Scores)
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

	// 家庭/熟人稍多设备跨省合用：5 个家宽直连网段 + 节点跨3省5网段 = 15+35=50 → 命中 co_use_watch（只提醒引导加购设备额度，不当内鬼）
	var coUseFetches []V2FetchObs
	for i := 0; i < 6; i++ {
		coUseFetches = append(coUseFetches, V2FetchObs{
			At: now.Add(-time.Duration(i*2) * time.Hour), IPKey: "IP-home-" + string(rune('a'+i%5)), NetKey: "NET-home-" + string(rune('a'+i%5)),
			UA: "clash-verge/v2.5", Family: "clash", Result: "ok", Class: ipintel.Class{Kind: ipintel.KindISP, Domestic: true, Country: "CN", ASN: uint32(4134 + i%2)},
		})
	}
	coUseHome := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-family-couse", Fetches: coUseFetches,
		Usage: V2UsageStats{Total30dGB: 65, Recent7dGB: 18, ActiveDays: 22, HasActiveSub: true},
		Node:  V2NodeAccessSummary{TotalEvents: 800, CleanResMobNets: 5, MaxResMobNetsPerDay: 4, DomesticProvinces: 3, Provinces: []string{"广东省", "广西壮族自治区", "湖南省"}, NonCheckCount: 300},
	}, DefaultV2Config())
	if coUseHome.Disposition != V2DispositionCoUseWatch || coUseHome.Strong || coUseHome.ManualReviewRequired || coUseHome.PrimaryTrack != TrackResell {
		t.Fatalf("多省持续家庭合用应落入 co_use_watch（仅提醒/加购额度，不当内鬼），得到 %+v", coUseHome)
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

	// 实时路径：snap.ownIPs 里的地址不写进 Redis HLL、也不扣机房地点分，正常客户端放行；但行为类异常（curl UA 分 / 高频枚举 / 单令牌超限）仍照常拦截
	mr := miniredis.RunT(t)
	s := New(nil, nil, nil)
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	s.UseIPClass(fakeClass{ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh}})
	snap := buildSnapshot(model.Settings{
		Mode:            ModeEnforce,
		BlockDatacenter: true,
		ScoreObserve:    45,
		ScoreBlock:      80,
		SubEnumLimit:    3,
	}, nil)
	snap.ownIPs.add("203.0.113.99/32")
	snap.ownIPs.seal()
	s.snap.Store(snap)
	if got := s.Check(context.Background(), ScopeSubscription, "203.0.113.99", "clash.meta/1.18", "tok-own-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("正常客户端走自家出口不应被机房或评分误拦：got=%s", got)
	}
	if len(mr.Keys()) != 0 {
		t.Fatalf("自家出口不应写入令牌 HLL：%v", mr.Keys())
	}
	// 用脚本 UA 走自家出口：不再因 datacenter+40 到 90 直接封，但 UA_script 50 分仍需进观察线（>=45）
	if got := s.Check(context.Background(), ScopeSubscription, "203.0.113.99", "curl/8.5", "tok-own-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("观察线只记录不阻断：got=%s", got)
	}
	ev := <-s.events
	if ev.Reason != ReasonScoreObserve || ev.Detail != "50 分：ua_script" {
		t.Fatalf("自家出口挂脚本 UA 仍应计入 UA 行为分（不含 datacenter 地点分），得 %+v", ev)
	}

	// 内鬼走自家出口高频枚举不存在令牌（2 倍放宽后为 6 个）：第 6 次起必须触发 ReasonTokenEnum 并拦截
	for i := 0; i < 6; i++ {
		s.NoteDenied(context.Background(), "203.0.113.99", "bad-guess-"+string(rune('a'+i))+"-xxxxxxxx")
	}
	if got, _ := s.CheckPull(context.Background(), "203.0.113.99", "clash.meta/1.18", "tok-own-aaaaaaaa"); got != DecisionBlock {
		t.Fatalf("自家出口高频枚举必须被 ReasonTokenEnum 拦截：got=%s", got)
	}
	enumEv := <-s.events
	if enumEv.Reason != ReasonTokenEnum || enumEv.Verdict != VerdictBlocked {
		t.Fatalf("拦截原因应为 token_enum/blocked，得 %+v", enumEv)
	}
}

func TestOwnExitRateLimitIsolatedPerToken(t *testing.T) {
	ctx := context.Background()
	lim := &keyRecordingLimiter{denyKeys: map[string]bool{}}
	s := New(nil, nil, lim)
	snap := buildSnapshot(model.Settings{Mode: ModeEnforce, SubIPPerMinute: 10}, nil)
	snap.ownIPs.add("203.0.113.88/32")
	snap.ownIPs.seal()
	s.snap.Store(snap)

	tokA := TokenHash("tok-abusive-aaaa")
	lim.denyKeys["203.0.113.88:"+tokA[:16]] = true

	if got := s.Check(ctx, ScopeSubscription, "203.0.113.88", "clash", "tok-abusive-aaaa"); got != DecisionBlock {
		t.Fatalf("同自家出口上超限的令牌应被限速拦截：got=%s", got)
	}
	if got := s.Check(ctx, ScopeSubscription, "203.0.113.88", "clash", "tok-normal-bbbbbb"); got != DecisionPass {
		t.Fatalf("同自家出口上的其余正常令牌不应受牵连：got=%s", got)
	}

	// 整个出口的共用额度用完后，换一个随机令牌也换不出新额度（令牌在认证前，不能当凭据分桶）
	lim.denyKeys["203.0.113.88"] = true
	if got := s.Check(ctx, ScopeSubscription, "203.0.113.88", "clash", "tok-random-cccccc"); got != DecisionBlock {
		t.Fatalf("自家出口总额度用完后换随机令牌仍应被拦：got=%s", got)
	}
}

type keyRecordingLimiter struct {
	denyKeys map[string]bool
}

func (k *keyRecordingLimiter) Allow(_ context.Context, _ ratelimit.Rule, key string) error {
	if k.denyKeys[key] {
		return context.DeadlineExceeded
	}
	return nil
}

func hasV2Atom(v V2Verdict, code string) bool {
	for _, a := range v.Atoms {
		if a.Code == code {
			return true
		}
	}
	return false
}

func TestGuardV2RevokedLinkForeignPullAtom(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// 1. 命中例：换链后本人 ok 走自家出口 + clash-verge/v2.5.10，
	//    同时旧链接跨多天遭 3+ 个非自家非共用陌生网段用不同客户端拉取 -> revoked_link_foreign_pull:40 + low_usage_pull_divergence:45 = Leak 85 -> insider_candidate
	hit := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-revoked-leak-hit",
		Fetches: []V2FetchObs{
			{At: now.Add(-120 * time.Hour), IPKey: "IP-own", NetKey: "NET-own", UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok", Own: true},
			{At: now.Add(-48 * time.Hour), IPKey: "IP-own", NetKey: "NET-own", UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok", Own: true},
			{At: now.Add(-72 * time.Hour), IPKey: "IP-ext-1", NetKey: "NET-ext-1", UA: "FlClash/v0.9.2 clash-verge Platform/windows", Family: "clash", Result: "revoked"},
			{At: now.Add(-48 * time.Hour), IPKey: "IP-ext-2", NetKey: "NET-ext-2", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "revoked"},
			{At: now.Add(-24 * time.Hour), IPKey: "IP-ext-3", NetKey: "NET-ext-3", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "revoked"},
		},
		Usage: V2UsageStats{Total30dGB: 0.4, ActiveDays: 3, HasActiveSub: true},
	}, DefaultV2Config())
	if !hasV2Atom(hit, "revoked_link_foreign_pull") {
		t.Fatalf("应命中 revoked_link_foreign_pull 原子：atoms=%+v evidence=%+v", hit.Atoms, hit.Evidence)
	}
	if hit.Disposition != V2DispositionInsiderCandidate || hit.Scores.Leak < 75 || !hit.Strong {
		t.Fatalf("正交外源失效拉取叠加低流背离应升级 insider_candidate：got=%s strong=%v scores=%+v", hit.Disposition, hit.Strong, hit.Scores)
	}
	if hit.Evidence.ForeignRevokedNets != 3 || hit.Evidence.RevokedOverlapNets != 0 || hit.Evidence.ForeignRevokedDays != 3 {
		t.Fatalf("revoked 证据统计不对：%+v", hit.Evidence)
	}

	// 2. 边界：仅有 1–2 个陌生网段拉取 -> 只记录进 evidence，绝不加分
	twoNets := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-revoked-two-nets",
		Fetches: []V2FetchObs{
			{At: now.Add(-96 * time.Hour), IPKey: "IP-own", NetKey: "NET-own", UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok", Own: true},
			{At: now.Add(-72 * time.Hour), IPKey: "IP-ext-1", NetKey: "NET-ext-1", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked"},
			{At: now.Add(-24 * time.Hour), IPKey: "IP-ext-2", NetKey: "NET-ext-2", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked"},
		},
		Usage: V2UsageStats{Total30dGB: 0.4, ActiveDays: 3, HasActiveSub: true},
	}, DefaultV2Config())
	if hasV2Atom(twoNets, "revoked_link_foreign_pull") || twoNets.Evidence.ForeignRevokedNets != 2 {
		t.Fatalf("foreignRevokedNets=2 应只记录不加分：atoms=%+v evidence=%+v", twoNets.Atoms, twoNets.Evidence)
	}

	// 3a. 反例：revoked 网段与本人 ok 网段重合（哪怕同链在 3 个动态网段也收到 revoked）= 本人旧设备，不加分
	overlapSelf := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-revoked-self-overlap",
		Fetches: []V2FetchObs{
			{At: now.Add(-96 * time.Hour), IPKey: "IP-home", NetKey: "NET-home", UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok"},
			{At: now.Add(-72 * time.Hour), IPKey: "IP-home", NetKey: "NET-home", UA: "clash-verge/v2.5.10", Family: "clash", Result: "revoked"},
			{At: now.Add(-48 * time.Hour), IPKey: "IP-mob-1", NetKey: "NET-mob-1", UA: "clash-verge/v2.5.10", Family: "clash", Result: "revoked"},
			{At: now.Add(-24 * time.Hour), IPKey: "IP-mob-2", NetKey: "NET-mob-2", UA: "clash-verge/v2.5.10", Family: "clash", Result: "revoked"},
			{At: now.Add(-12 * time.Hour), IPKey: "IP-mob-3", NetKey: "NET-mob-3", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked"},
		},
		Usage: V2UsageStats{Total30dGB: 0.9, ActiveDays: 5, HasActiveSub: true},
	}, DefaultV2Config())
	if hasV2Atom(overlapSelf, "revoked_link_foreign_pull") || overlapSelf.Evidence.RevokedOverlapNets != 1 {
		t.Fatalf("revoked 与 ok 网段重合时属本人旧设备，不得加分：atoms=%+v evidence=%+v", overlapSelf.Atoms, overlapSelf.Evidence)
	}

	// 3b. 反例：所有 revoked 拉取使用与本人 ok 一致的客户端版本 -> 不触发外泄加分
	sameClient := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-revoked-same-client",
		Fetches: []V2FetchObs{
			{At: now.Add(-96 * time.Hour), IPKey: "IP-home", NetKey: "NET-home", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "ok"},
			{At: now.Add(-72 * time.Hour), IPKey: "IP-cell-1", NetKey: "NET-cell-1", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "revoked"},
			{At: now.Add(-48 * time.Hour), IPKey: "IP-cell-2", NetKey: "NET-cell-2", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "revoked"},
			{At: now.Add(-24 * time.Hour), IPKey: "IP-cell-3", NetKey: "NET-cell-3", UA: "FlClash/v0.9.3 clash-verge Platform/android", Family: "clash", Result: "revoked"},
		},
		Usage: V2UsageStats{Total30dGB: 2.0, ActiveDays: 6, HasActiveSub: true},
	}, DefaultV2Config())
	if hasV2Atom(sameClient, "revoked_link_foreign_pull") {
		t.Fatalf("同一客户端版本漫游触发 revoked 不得误加外泄分：atoms=%+v", sameClient.Atoms)
	}

	// 4. 反例（自家/共用出口）：revoked 仅发生在自家节点(Own)或共用出口(SharedExit/SharedUsers>=8) -> 全部剔除，不加分
	ownAndShared := EvalAccountV2(now, V2AccountInput{
		AccountID: "U-revoked-own-shared",
		Fetches: []V2FetchObs{
			{At: now.Add(-96 * time.Hour), IPKey: "IP-home", NetKey: "NET-home", UA: "clash-verge/v2.5.10", Family: "clash", Result: "ok"},
			{At: now.Add(-72 * time.Hour), IPKey: "IP-own-1", NetKey: "NET-own-1", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked", Own: true},
			{At: now.Add(-48 * time.Hour), IPKey: "IP-own-2", NetKey: "NET-own-2", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked", Own: true},
			{At: now.Add(-36 * time.Hour), IPKey: "IP-sh-1", NetKey: "NET-sh-1", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked", SharedExit: true, SharedUsers: 12},
			{At: now.Add(-24 * time.Hour), IPKey: "IP-sh-2", NetKey: "NET-sh-2", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked", SharedUsers: 10},
			{At: now.Add(-12 * time.Hour), IPKey: "IP-sh-3", NetKey: "NET-sh-3", UA: "FlClash/v0.9.3", Family: "clash", Result: "revoked", SharedUsers: 9},
		},
		Usage: V2UsageStats{Total30dGB: 0.4, ActiveDays: 3, HasActiveSub: true},
	}, DefaultV2Config())
	if hasV2Atom(ownAndShared, "revoked_link_foreign_pull") || ownAndShared.Evidence.ForeignRevokedNets != 0 {
		t.Fatalf("Own 与 SharedExit revoked 拉取必须全数剔除：atoms=%+v evidence=%+v", ownAndShared.Atoms, ownAndShared.Evidence)
	}
}
