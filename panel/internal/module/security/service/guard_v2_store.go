package service

import (
	"context"
	"encoding/json"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/model"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const v2NodeDetailMaxCandidates = 200

// mergeGuardV2Verdicts 在 legacy 行为规则计算完成后并行执行 Guard v2 三轨去重评估：
//   1. 组装每个被评估账号的脱敏拉取观测（含 Own / SharedExit / 内鬼情报库 / 黑名单规则匹配）、30d+7d 用量与节点拓扑事实；
//   2. 运行 EvalBatchV2 并输出 legacy vs v2 影子比对统计日志；
//   3. 将 Guard v2 三轨得分、主轨、处置等级、人工审核标记、高活跃黑名单仅留档备注与完整证据链 JSON 合入 guard_verdicts。
func (s *Service) mergeGuardV2Verdicts(
	ctx context.Context,
	now time.Time,
	evaluated []uuid.UUID,
	rows []FetchRow,
	fact7dOf map[uuid.UUID]AccountFact,
	resellerOwners map[uuid.UUID]struct{},
	isOwnIP func(string) bool,
	classify func(string) ipintel.Class,
	shared map[string]int,
	nodeFacts map[uuid.UUID]NodeRuleFact,
	entry map[uuid.UUID][]Hit,
	legacyVerdicts []model.Verdict,
) ([]model.Verdict, error) {
	if len(evaluated) == 0 {
		return legacyVerdicts, nil
	}

	fact30dOf := fact7dOf
	if s.behavior != nil {
		if f30, err := s.behavior.AccountFacts(ctx, now.Add(-30*24*time.Hour)); err == nil && len(f30) > 0 {
			m := make(map[uuid.UUID]AccountFact, len(f30))
			for _, f := range f30 {
				m[f.UserID] = f
			}
			fact30dOf = m
		}
	}

	insiderExact := map[string]bool{}
	insiderNet := map[string]bool{}
	blacklistSet := newIPSet()
	if s.repo != nil {
		if ips, err := s.repo.AllInsiderIPs(ctx); err == nil {
			for _, raw := range ips {
				if a, perr := netip.ParseAddr(strings.TrimSpace(raw)); perr == nil {
					ipStr := a.Unmap().String()
					insiderExact[ipStr] = true
					if nk := V2NetworkKey(ipStr, 48); nk != "" {
						insiderNet[nk] = true
					}
				}
			}
		}
		if rules, err := s.repo.AllRules(ctx, now); err == nil {
			for _, r := range rules {
				if r.Kind == KindIP && r.Action == ActionDeny && (r.Scope == ScopeAll || r.Scope == ScopeSubscription) {
					blacklistSet.add(r.Value)
				}
			}
		}
	}
	blacklistSet.seal()
	curSnap := s.snap.Load()

	cfg := DefaultV2Config()
	fetchesByUser := make(map[uuid.UUID][]V2FetchObs, len(evaluated))
	userHasBlacklist := make(map[uuid.UUID]bool)
	for _, r := range rows {
		if r.Reseller || r.UserID == nil || r.IP == "" || SourceQuality(r.IP) == "loopback" {
			continue
		}
		uid := *r.UserID
		own := isOwnIP(r.IP)
		cls := classify(r.IP)
		nk := V2NetworkKey(r.IP, 48)
		var isV6, blk, inExact, inNet bool
		if a, perr := netip.ParseAddr(strings.TrimSpace(r.IP)); perr == nil {
			a = a.Unmap()
			isV6 = a.Is6()
			ipStr := a.String()
			inExact = insiderExact[ipStr]
			inNet = !inExact && nk != "" && insiderNet[nk]
			blk = !own && (blacklistSet.has(a) || snapIPDenied(curSnap, a))
		}
		if blk {
			userHasBlacklist[uid] = true
		}
		shUsers := shared[sourceNet(r.IP)]
		fetchesByUser[uid] = append(fetchesByUser[uid], V2FetchObs{
			At:          r.At,
			IPKey:       r.IP,
			NetKey:      nk,
			IsV6:        isV6,
			UA:          r.UserAgent,
			Family:      r.Family,
			Result:      r.Result,
			Own:         own,
			SharedExit:  !own && shUsers >= cfg.SharedExitMinUsers,
			SharedUsers: shUsers,
			Blacklist:   blk,
			InsiderSrc:  inExact,
			InsiderNet:  inNet,
			Class:       cls,
		})
	}

	inputs := make([]V2AccountInput, 0, len(evaluated))
	detailQueried := 0
	for _, uid := range evaluated {
		_, isReseller := resellerOwners[uid]
		if isReseller {
			inputs = append(inputs, V2AccountInput{
				AccountID: uid.String(),
				Usage:     V2UsageStats{IsResellerOwner: true},
			})
			continue
		}

		f7, has7 := fact7dOf[uid]
		f30, has30 := fact30dOf[uid]
		recent7dGB := float64(f7.UsedBytes) / float64(1<<30)
		total30dGB := recent7dGB
		if has30 {
			if gb30 := float64(f30.UsedBytes) / float64(1<<30); gb30 > total30dGB {
				total30dGB = gb30
			}
		}
		created := f7.Created
		if created.IsZero() && has30 {
			created = f30.Created
		}
		var subAgeH float64
		if !created.IsZero() && now.After(created) {
			subAgeH = now.Sub(created).Hours()
		}

		fetches := fetchesByUser[uid]
		nf := nodeFacts[uid]
		activeDays := nf.ActiveDays
		cleanResMobNets := max(nf.CleanResMobNets, nf.MaxDevices)
		maxResMobPerDay := nf.MaxDevices

		if s.node != nil && activeDays == 0 && total30dGB >= cfg.DampingMin7dGB && detailQueried < v2NodeDetailMaxCandidates &&
			(userHasBlacklist[uid] || len(fetches) >= 5 || nf.DeviceDays > 0 || nf.SharedWith > 0) {
			detailQueried++
			if nu, err := s.node.Usage(ctx, uid, 30); err == nil {
				for _, d := range nu.Days {
					if d.Bytes > 0 || d.Devices > 0 {
						activeDays++
					}
					if d.Devices > maxResMobPerDay {
						maxResMobPerDay = d.Devices
					}
				}
				if cleanResMobNets == 0 && maxResMobPerDay > 0 {
					cleanResMobNets = maxResMobPerDay
				}
			}
		}

		pullDays := map[string]struct{}{}
		pullResMobNets := map[string]struct{}{}
		provincesSet := map[string]struct{}{}
		for _, fo := range fetches {
			isOK := fo.Result == "" || fo.Result == "ok" || fo.Result == "expired"
			if !isOK {
				continue
			}
			pullDays[fo.At.In(beijing).Format("2006-01-02")] = struct{}{}
			if !fo.Own && !fo.SharedExit && !IsProxyOrDCLike(fo.Class, false, false) {
				if fo.NetKey != "" {
					pullResMobNets[fo.NetKey] = struct{}{}
				}
				if s.geo != nil {
					if a, perr := netip.ParseAddr(strings.TrimSpace(fo.IPKey)); perr == nil {
						gv := s.geo.Lookup(a.Unmap())
						if reg := strings.TrimSpace(gv.Region); reg != "" && (fo.Class.Domestic || gv.Country == "CN" || gv.Country == "中国") {
							provincesSet[reg] = struct{}{}
						}
					}
				}
			}
		}
		if activeDays == 0 && recent7dGB >= cfg.DampingMin7dGB {
			activeDays = len(pullDays)
		}
		if cleanResMobNets == 0 && recent7dGB >= cfg.DampingMin7dGB {
			cleanResMobNets = len(pullResMobNets)
		}
		provinces := sortedKeys(provincesSet)

		foreignIdle := false
		for _, h := range entry[uid] {
			if h.Code == RuleForeignPaidIdle {
				foreignIdle = true
				break
			}
		}

		inputs = append(inputs, V2AccountInput{
			AccountID: uid.String(),
			Fetches:   fetches,
			Usage: V2UsageStats{
				Total30dGB:      total30dGB,
				Recent7dGB:      recent7dGB,
				ActiveDays:      activeDays,
				SubAgeHours:     subAgeH,
				HasActiveSub:    (has7 && f7.Active) || (has30 && f30.Active),
				IsResellerOwner: false,
			},
			Node: V2NodeAccessSummary{
				CleanResMobNets:        cleanResMobNets,
				MaxResMobNetsPerDay:    maxResMobPerDay,
				DomesticProvinces:      len(provinces),
				Provinces:              provinces,
				DedicatedScannerEvents: nf.ScannerEvents,
				ScannerSuppressedCount: nf.ScannerSuppressedCount,
				ForeignPaidIdle48h:     foreignIdle,
			},
		})
	}

	var v2Verdicts []V2Verdict
	if len(inputs) == 1 {
		v2Verdicts = []V2Verdict{EvalAccountV2(now, inputs[0], cfg)}
	} else {
		v2Verdicts = EvalBatchV2(now, inputs, cfg)
	}
	activeDaysByUser := make(map[uuid.UUID]int, len(inputs))
	for _, in := range inputs {
		if uid, perr := uuid.Parse(in.AccountID); perr == nil {
			activeDaysByUser[uid] = in.Usage.ActiveDays
		}
	}
	s.advanceObservingCanaries(ctx, now, rows, activeDaysByUser)
	legacyByUser := make(map[uuid.UUID]model.Verdict, len(legacyVerdicts))
	for _, lv := range legacyVerdicts {
		legacyByUser[lv.UserID] = lv
	}

	merged := make([]model.Verdict, 0, max(len(legacyVerdicts), len(v2Verdicts)))
	handled := make(map[uuid.UUID]bool, len(v2Verdicts))
	v2Flagged, reviewQueueCount, archiveOnlyCount := 0, 0, 0

	for _, vr := range v2Verdicts {
		uid, err := uuid.Parse(vr.AccountID)
		if err != nil {
			continue
		}
		handled[uid] = true
		if vr.IsResellerOwner {
			continue
		}
		if vr.CompatVerdict != "" {
			v2Flagged++
		}
		manualReview := vr.ManualReviewRequired && !s.IsInsiderAccount(uid)
		if manualReview {
			reviewQueueCount++
		}
		if vr.ArchiveOnlyNote != "" {
			archiveOnlyCount++
		}

		leg, hasLeg := legacyByUser[uid]
		if !hasLeg && vr.CompatVerdict == "" && vr.ArchiveOnlyNote == "" {
			continue
		}
		evJSON := marshalV2Evidence(vr.Evidence)
		if hasLeg {
			leg.Disposition = vr.Disposition
			leg.PrimaryTrack = vr.PrimaryTrack
			leg.LeakScore = vr.Scores.Leak
			leg.AbuseScore = vr.Scores.Abuse
			leg.ResellScore = vr.Scores.Resell
			leg.ManualReviewRequired = manualReview
			leg.ArchiveOnlyNote = vr.ArchiveOnlyNote
			leg.V2Evidence = evJSON
			merged = append(merged, leg)
			continue
		}
		compatVerdict := vr.CompatVerdict
		if compatVerdict != VerdictWatch && compatVerdict != VerdictWouldBan {
			compatVerdict = VerdictWatch
		}
		merged = append(merged, model.Verdict{
			UserID:               uid,
			Verdict:              compatVerdict,
			Score:                vr.MaxScore,
			Rules:                len(vr.Atoms),
			Strong:               vr.Strong,
			Disposition:          vr.Disposition,
			PrimaryTrack:         vr.PrimaryTrack,
			LeakScore:            vr.Scores.Leak,
			AbuseScore:           vr.Scores.Abuse,
			ResellScore:          vr.Scores.Resell,
			ManualReviewRequired: manualReview,
			ArchiveOnlyNote:      vr.ArchiveOnlyNote,
			V2Evidence:           evJSON,
			UpdatedAt:            now,
		})
	}

	for uid, leg := range legacyByUser {
		if !handled[uid] {
			if leg.V2Evidence == "" {
				leg.V2Evidence = "{}"
			}
			merged = append(merged, leg)
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].UserID.String() < merged[j].UserID.String() })

	plog.From(ctx).Info("Guard v2 行为评估与影子比对完成",
		zap.Int("evaluated", len(inputs)),
		zap.Int("legacy_flagged", len(legacyVerdicts)),
		zap.Int("v2_flagged", v2Flagged),
		zap.Int("review_queue", reviewQueueCount),
		zap.Int("archive_only", archiveOnlyCount),
	)
	return merged, nil
}

func snapIPDenied(snap *snapshot, a netip.Addr) bool {
	if snap == nil {
		return false
	}
	sr := snap.scopes[ScopeSubscription]
	if sr == nil {
		return false
	}
	return sr.ipDeny.has(a) || sr.ipAutoBan.has(a)
}

func marshalV2Evidence(ev V2EvidenceChain) string {
	if ev.CleanClientFamilies == nil {
		ev.CleanClientFamilies = []string{}
	}
	if ev.DomesticProvinces == nil {
		ev.DomesticProvinces = []string{}
	}
	if ev.CloudClusterPeers == nil {
		ev.CloudClusterPeers = []string{}
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// advanceObservingCanaries 在行为评估周期里推进观察中唯一诱饵的领走先验（RecordCanaryDelivery）、
// 外部扫描命中（EvaluateCanaryEvent）与长期清白退组（AdvanceCanaryLifecycle）。
func (s *Service) advanceObservingCanaries(ctx context.Context, now time.Time, fetchRows []FetchRow, activeDays map[uuid.UUID]int) {
	if s.repo == nil {
		return
	}
	observing, _, err := s.repo.ListCanaryBindings(ctx, CanaryStatusObserving, 500, 0)
	if err != nil || len(observing) == 0 {
		return
	}
	fetchesByUser := map[uuid.UUID][]FetchRow{}
	knownIPsByUser := map[uuid.UUID]map[string]struct{}{}
	for _, r := range fetchRows {
		if r.UserID == nil || (r.Result != "ok" && r.Result != "expired") {
			continue
		}
		uid := *r.UserID
		fetchesByUser[uid] = append(fetchesByUser[uid], r)
		if r.IP != "" {
			m := knownIPsByUser[uid]
			if m == nil {
				m = map[string]struct{}{}
				knownIPsByUser[uid] = m
			}
			m[r.IP] = struct{}{}
		}
	}

	scannerRows, _ := s.repo.ScannerSources(ctx, now.AddDate(0, 0, -usagesvc.ScannerLinkDays), scannerScenarios, scannerLinkMinEvents, 200)
	cfg := DefaultCanaryConfig()
	changedWatch := false

	for _, row := range observing {
		if row.Retired {
			continue
		}
		cb := canaryBindingFromRow(row)
		dirty := false

		cutoff := row.AssignedAt
		if row.LastDeliveredAt != nil && row.LastDeliveredAt.After(cutoff) {
			cutoff = *row.LastDeliveredAt
		}
		for _, fr := range fetchesByUser[row.UserID] {
			if (fr.SubscriptionID == nil || *fr.SubscriptionID == row.SubscriptionID) && fr.At.After(cutoff) {
				cb = RecordCanaryDelivery(cb, fr.At)
				dirty = true
			}
		}

		if cb.DeliveredPulls > 0 && cb.Status == CanaryStatusObserving {
			for _, sc := range scannerRows {
				nextCB, verdict := EvaluateCanaryEvent(cb, CanaryTriggerEvent{
					OccurredAt: sc.LastSeen,
					Kind:       CanaryTriggerExternalProbe,
					SourceIP:   sc.Source,
					TargetIP:   strings.TrimSpace(sc.Source),
				}, knownIPsByUser[row.UserID], cfg)
				if verdict.Transitioned || nextCB.SelfCheckHits != cb.SelfCheckHits {
					cb = nextCB
					dirty = true
					if verdict.Transitioned {
						break
					}
				}
			}
		}

		if cb.Status == CanaryStatusObserving {
			nextCB, verdict := AdvanceCanaryLifecycle(cb, activeDays[row.UserID], now, cfg)
			if verdict.Transitioned {
				cb = nextCB
				dirty = true
			}
		}
		if !dirty {
			continue
		}

		upd := row
		upd.Status = cb.Status
		upd.FirstDeliveredAt = cb.FirstDeliveredAt
		upd.LastDeliveredAt = cb.LastDeliveredAt
		upd.DeliveredPulls = cb.DeliveredPulls
		upd.SelfCheckHits = cb.SelfCheckHits
		upd.HostileHits = cb.HostileHits
		upd.LastHostileAt = cb.LastHostileAt
		upd.DecidedAt = cb.DecidedAt
		upd.DecisionReason = cb.DecisionReason
		upd.Retired = cb.Retired
		if err := s.repo.UpsertCanaryBinding(ctx, upd); err != nil {
			plog.From(ctx).Warn("推进唯一诱饵状态落库失败", zap.String("binding_id", upd.BindingID), zap.Error(err))
			continue
		}
		if upd.Status == CanaryStatusCleared {
			if curGroup, gerr := s.repo.WatchGroupOf(ctx, upd.SubscriptionID); gerr == nil && curGroup != nil {
				if err := s.repo.InsertWatchMemberEvent(ctx, model.WatchMemberEvent{
					SubscriptionID: upd.SubscriptionID,
					UserID:         upd.UserID,
					Action:         model.WatchActionRelease,
					Reason:         upd.DecisionReason,
				}); err == nil {
					changedWatch = true
				}
			}
		}
	}
	if changedWatch {
		s.refreshWatch(ctx)
	}
}
