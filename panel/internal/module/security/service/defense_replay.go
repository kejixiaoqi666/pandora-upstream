package service

// 误判回放（DEF-305）：把「认证成功的用户来自机房网段」记下来，启用「封国内机房」之前先看这份记录。
// 在线上报里的用户已经通过了节点认证（有效 uid 且在名单内），他们的来源若落在被判为机房 / 扫描器的网段里，
// 说明封这个网段会误伤真人（公司出口、校园云桌面、自家中转、合作机房）。
// 只记机房 / 扫描器类来源的 IP 前缀与归类，不记用户、订阅、节点；保留 30 天（retention.go）。

import (
	"context"
	"net/netip"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

const (
	// DefenseReplayMinDays 是「封国内机房」启用前至少要观察的天数。
	DefenseReplayMinDays = 30
	// replayMaxSources 是一次回放最多列出的来源数（超出只给总数）。
	replayMaxSources = 500
	// recordAuthMax 限制一批在线上报里最多记多少个新来源，防异常上报放大写入。
	recordAuthMax = 200
)

// RecordAuthSources 记一批认证成功的来源里属于机房 / 扫描器类的那些（node 的在线入账按条目顺序把地址摊平传进来）。
// 失败只丢这次记录，不影响在线上报本身。
func (s *Service) RecordAuthSources(ctx context.Context, ips []netip.Addr) {
	now := s.clock().UTC().Truncate(time.Microsecond)
	if !s.obsStarted.Load() {
		if err := s.repo.StartDefenseObservation(ctx, now); err != nil {
			return
		}
		s.obsStarted.Store(true)
	}
	seen := map[string]bool{}
	var rows []repo.AuthSourceRow
	for _, ip := range ips {
		if !ip.IsValid() {
			continue
		}
		p := sourcePrefix(ip)
		key := p.Addr().String()
		if seen[key] {
			continue
		}
		seen[key] = true
		c := s.classify(ctx, p.Addr())
		if c.Kind != ipintel.KindDatacenter && c.Kind != ipintel.KindScanner {
			continue
		}
		if rows = append(rows, authSourceRow(key, c)); len(rows) >= recordAuthMax {
			break
		}
	}
	if len(rows) == 0 {
		return
	}
	// 一批一条语句、一次异步提交（监控数据，见 tx.Manager.DoAsyncCommit）：以前逐条各提交一次，每次都等一次落盘
	_ = s.tx.DoAsyncCommit(ctx, func(ctx context.Context) error {
		return s.repo.UpsertAuthSources(ctx, rows, now)
	})
}

// ReplaySource 是回放里的一个来源。
type ReplaySource struct {
	Source     string // IPv4 地址或 IPv6 /64 前缀地址
	Class      ipintel.Class
	FirstSeen  time.Time
	LastSeen   time.Time
	Hits       int64
	Exemption  ExemptionSource // 空表示没有任何豁免
	ExemptNote string
	// Own 为真表示这个来源被标成「自己的机器」（不是豁免，见 defense_own.go）；OwnID、OwnNote 是那条标记。
	Own     bool
	OwnID   uuid.UUID
	OwnNote string
	// Blockable 为真表示「封国内机房」会封这个来源（policyBlocks：把握高的国内云厂商）；把握中、低的不在封禁范围里。
	Blockable bool
}

// ReplayReport 是误判回放的结果。
type ReplayReport struct {
	// ObservedSince 是开始记录的时间；nil 表示还没记过。
	ObservedSince *time.Time
	ObservedDays  int
	// DomesticSources 是认证成功过的国内机房 / 扫描器类来源（最多 replayMaxSources 个，高置信度、未覆盖的在前）。
	DomesticSources []ReplaySource
	DomesticTotal   int
	// Uncovered 是还没被自家服务器、人工豁免覆盖，也没标成自己的机器的数量；
	// HighUncovered 是其中「封国内机房」真会封的（Blockable），门禁与风险等级只看它。
	Uncovered     int
	HighUncovered int
	// OverseasDatacenter 是认证成功过的境外机房来源数，仅供参考（境外机房不受「封国内机房」影响）。
	OverseasDatacenter int
	// OwnMarked 是标成「自己的机器」的来源数：不算还没登记（有人看过），但也不是豁免。
	OwnMarked   int
	GateOK      bool
	GateReasons []string
	// Risk 是手动切到「强制执行」的风险等级（1 可以启用 … 4 危险），切换时要按它确认。
	Risk RiskLevel
}

// DomesticDatacenterReplay 生成回放报告与启用门禁结论。
func (s *Service) DomesticDatacenterReplay(ctx context.Context) (ReplayReport, error) {
	now := s.clock().UTC()
	rep := ReplayReport{DomesticSources: []ReplaySource{}, GateReasons: []string{}}
	since, err := s.repo.DefenseObservationStart(ctx)
	if err != nil {
		return rep, err
	}
	if since != nil {
		t := since.UTC()
		rep.ObservedSince = &t
		if d := now.Sub(t); d > 0 {
			rep.ObservedDays = int(d / (24 * time.Hour))
		}
	}
	rows, err := s.repo.ListAuthSources(ctx, now.AddDate(0, 0, -DefenseAuthSourceRetentionDays))
	if err != nil {
		return rep, err
	}
	set, err := s.loadExemptions(ctx, now)
	if err != nil {
		return rep, err
	}
	own, err := s.listOwnSources(ctx)
	if err != nil {
		return rep, err
	}
	for _, r := range rows {
		ip, err := netip.ParseAddr(r.Source)
		if err != nil {
			continue
		}
		if r.Kind == string(ipintel.KindDatacenter) && !r.Domestic {
			rep.OverseasDatacenter++
			continue
		}
		if !r.Domestic {
			continue
		}
		p := sourcePrefix(ip)
		src := ReplaySource{Source: r.Source, Class: classFromRow(r), FirstSeen: r.FirstSeen.UTC(), LastSeen: r.LastSeen.UTC(), Hits: r.Hits}
		src.Blockable = policyBlocks(src.Class)
		if how, note, ok := set.match(p); ok {
			src.Exemption, src.ExemptNote = how, note
		} else if o, ok := ownMatch(own, p); ok {
			// 自己的机器：有人看过，不算还没登记；不是豁免，封国内机房照样封
			src.Own, src.OwnID, src.OwnNote = true, o.ID, o.Note
			rep.OwnMarked++
		} else {
			rep.Uncovered++
			if src.Blockable {
				rep.HighUncovered++
			}
		}
		rep.DomesticSources = append(rep.DomesticSources, src)
	}
	rep.DomesticTotal = len(rep.DomesticSources)
	sort.SliceStable(rep.DomesticSources, func(i, j int) bool {
		a, b := rep.DomesticSources[i], rep.DomesticSources[j]
		if ac, bc := coveredStrict(a), coveredStrict(b); ac != bc {
			return !ac
		}
		if ah, bh := a.Class.Confidence == ipintel.ConfHigh, b.Class.Confidence == ipintel.ConfHigh; ah != bh {
			return ah
		}
		if !a.LastSeen.Equal(b.LastSeen) {
			return a.LastSeen.After(b.LastSeen)
		}
		return a.Source < b.Source
	})
	if len(rep.DomesticSources) > replayMaxSources {
		rep.DomesticSources = rep.DomesticSources[:replayMaxSources]
	}
	switch {
	case rep.ObservedSince == nil:
		rep.GateReasons = append(rep.GateReasons, "还没开始记录认证来源，需要先观察至少 30 天")
	case rep.ObservedDays < DefenseReplayMinDays:
		rep.GateReasons = append(rep.GateReasons, "观察期不足 30 天")
	}
	// 只看真会被封的（把握高的国内云厂商）：把握中、低的不在「封国内机房」的封禁范围里，登不登记都不影响
	if rep.HighUncovered > 0 {
		rep.GateReasons = append(rep.GateReasons, "还有会被封的国内云厂商来源没有登记豁免，需要逐个确认")
	}
	rep.GateOK = len(rep.GateReasons) == 0
	rep.Risk = riskOf(rep)
	return rep, nil
}

// coveredStrict 报告来源是否已有人处理过（自家服务器、人工豁免、标成自己的机器），排序时排在还没处理的后面。
func coveredStrict(r ReplaySource) bool {
	return r.Exemption == ExemptInfra || r.Exemption == ExemptManual || r.Own
}
