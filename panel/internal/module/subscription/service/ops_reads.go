package service

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

var _ identitysvc.OpsSubscriptions = (*Service)(nil)

// NodeUIDsByUser 实现 identity 的 OpsSubscriptions：用户全部订阅的节点用户号（升序、去重）。
func (s *Service) NodeUIDsByUser(ctx context.Context, userID uuid.UUID) ([]int64, error) {
	rows, err := s.repo.SubscriptionsByUsers(ctx, []uuid.UUID{userID})
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]int64, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.NodeUID)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// UserIDsBySubFilter 按订阅条件给出用户 id 与排除语义。
func (s *Service) UserIDsBySubFilter(ctx context.Context, f identitysvc.SubFilter) (ids []uuid.UUID, exclude bool, err error) {
	now := s.clock()

	// 套餐、到期区间都说的是「当前订阅」，从没有过订阅的人不可能满足
	byCurrent := f.PlanID != nil || f.ExpireFrom != nil || f.ExpireTo != nil
	if f.State == "none" {
		if byCurrent {
			return []uuid.UUID{}, false, nil
		}
		ids, err = s.repo.OpsUsersWithAny(ctx)
		return ids, true, subErr(err)
	}
	if f.State == "" && !byCurrent {
		return nil, false, nil
	}

	var requireLive *bool
	switch f.State {
	case "active":
		live := true
		requireLive = &live
	case "expired":
		live := false
		requireLive = &live
	}

	ids, err = s.repo.OpsMatchUsers(ctx, repo.OpsMatch{
		Now:         now,
		RequireLive: requireLive,
		PlanID:      f.PlanID,
		EndFrom:     f.ExpireFrom,
		EndTo:       f.ExpireTo,
	})
	return ids, false, subErr(err)
}

// TrialUserIDs 实现 identity 的 OpsSubscriptions：领过注册试用的全部用户 id。
func (s *Service) TrialUserIDs(ctx context.Context) ([]uuid.UUID, error) {
	ids, err := s.repo.TrialUserIDs(ctx)
	return ids, subErr(err)
}

// CurrentSubs 批量取用户的当前订阅摘要。
func (s *Service) CurrentSubs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]identitysvc.CurrentSub, error) {
	rows, err := s.repo.OpsCurrentByUsers(ctx, userIDs, s.clock())
	if err != nil {
		return nil, subErr(err)
	}
	planSet := make(map[uuid.UUID]struct{}, len(rows))
	for _, r := range rows {
		planSet[r.PlanID] = struct{}{}
	}
	planIDs := make([]uuid.UUID, 0, len(planSet))
	for id := range planSet {
		planIDs = append(planIDs, id)
	}
	plans, err := s.catalog.PlansByIDs(ctx, planIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]identitysvc.CurrentSub, len(rows))
	for _, r := range rows {
		name := ""
		if p, ok := plans[r.PlanID]; ok {
			name = p.Name
		}
		out[r.UserID] = identitysvc.CurrentSub{
			PlanName:  name,
			PeriodEnd: r.PeriodEnd,
			Permanent: r.Permanent,
			Live:      r.Live,
			LiveCount: r.LiveCount,
		}
	}
	return out, nil
}

// Fetches 是访问明细里的订阅拉取列表。
func (s *Service) Fetches(ctx context.Context, q identitysvc.FetchQuery) ([]identitysvc.FetchRecord, error) {
	// identity 按 offset+limit 取，再与审计归并后切页；这里只防无界（与 audit 同为 10000）
	limit := q.Limit
	if limit < 1 {
		limit = 50
	}
	if limit > 10000 {
		limit = 10000
	}
	outcome := q.Outcome
	if outcome != "" && outcome != "success" && outcome != "error" {
		outcome = ""
	}

	var ipHash []byte
	if strings.TrimSpace(q.IP) != "" {
		if s.delivery == nil || s.delivery.Hasher == nil {
			return nil, errs.Wrap(errs.Internal, errors.New("subscription: 拉取日志哈希未装配"))
		}
		ipHash = s.delivery.Hasher.HMAC(crypto.InfoHMACSubAudit, []byte(normalizeIPForHMAC(q.IP)))
	}

	rows, err := s.repo.OpsFetches(ctx, repo.OpsFetchFilter{
		IPHash:      ipHash,
		FilterUsers: q.FilterUsers,
		UserIDs:     q.UserIDs,
		Outcome:     outcome,
		Limit:       limit,
	})
	if err != nil {
		return nil, subErr(err)
	}
	return s.opsFetchRowsToRecords(rows), nil
}

// UserFetches 是画像里一个用户最近 50 次拉取与近 7 天成功拉取的不同来源数。
func (s *Service) UserFetches(ctx context.Context, userID uuid.UUID) ([]identitysvc.FetchRecord, int, error) {
	now := s.clock()
	rows, err := s.repo.OpsUserFetches(ctx, userID, 50)
	if err != nil {
		return nil, 0, subErr(err)
	}
	sources, err := s.repo.OpsFetchSources(ctx, userID, now.Add(-7*24*time.Hour))
	if err != nil {
		return nil, 0, subErr(err)
	}
	return s.opsFetchRowsToRecords(rows), sources, nil
}

// UserFetchHistory 是用户详情「订阅记录」：一个用户在 [from, to) 内的拉取（倒序翻页）与总条数。
func (s *Service) UserFetchHistory(ctx context.Context, userID uuid.UUID, from, to time.Time, limit, offset int) ([]identitysvc.FetchRecord, int64, error) {
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	rows, total, err := s.repo.OpsUserFetchPage(ctx, userID, from, to, limit, offset)
	if err != nil {
		return nil, 0, subErr(err)
	}
	return s.opsFetchRowsToRecords(rows), total, nil
}

func (s *Service) opsFetchRowsToRecords(rows []repo.OpsFetchRow) []identitysvc.FetchRecord {
	out := make([]identitysvc.FetchRecord, len(rows))
	for i, r := range rows {
		out[i] = identitysvc.FetchRecord{
			UserID:    r.UserID,
			RequestID: r.RequestID,
			IP:        s.openFetchLogField(r.IPEnc),
			UserAgent: s.openFetchLogField(r.UAEnc),
			Family:    r.UAFamily,
			Result:    r.Result,
			Format:    r.Format,
			At:        r.FetchedAt,
			Ops:       r.Ops,

			NodeCount:   r.NodeCount,
			Bytes:       r.BytesSent,
			TokenPrefix: r.TokenPrefix,
		}
	}
	return out
}

func (s *Service) openFetchLogField(enc []byte) string {
	if len(enc) == 0 || s.sealer == nil {
		return ""
	}
	plain, err := s.sealer.Open(enc, []byte(fetchLogAAD))
	if err != nil {
		return ""
	}
	return string(plain)
}

func normalizeIPForHMAC(ip string) string {
	raw := strings.TrimSpace(ip)
	if raw == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return addr.String()
	}
	return raw
}

// UserIDsByTraffic 实现 identity 的 OpsSubscriptions：按当前订阅主流量配额行的已用量圈用户 id（只保留命中的人）。
// 没有订阅、没有流量配额行的人不满足任何流量条件；调用方只在 f 非空时调用。
func (s *Service) UserIDsByTraffic(ctx context.Context, f identitysvc.TrafficFilter) ([]uuid.UUID, error) {
	ids, err := s.repo.OpsTrafficUsers(ctx, repo.OpsTrafficMatch{Now: s.clock(), UsedMin: f.UsedMin, UsedMax: f.UsedMax, PctMin: f.PctMin})
	return ids, subErr(err)
}

// TrafficUsed 实现 identity 的 OpsSubscriptions：批量取用户当前订阅主流量配额行的已用字节；没有订阅或没有流量配额行的不在结果里。
func (s *Service) TrafficUsed(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	rows, err := s.repo.OpsTrafficByUsers(ctx, userIDs, s.clock())
	if err != nil {
		return nil, subErr(err)
	}
	out := make(map[uuid.UUID]int64, len(rows))
	for _, r := range rows {
		out[r.UserID] = r.Consumed
	}
	return out, nil
}

// OnlineDevices 实现 identity 的 OpsSubscriptions：批量取用户名下生效订阅的在线设备数之和（每份订阅是跨节点去重的设备数，
// 窗口与设备限制同一个）。没有在线设备的用户不在结果里；在线计数没装配时全部按没有。给后台用户列表「按在线设备排序」找共享账号。
func (s *Service) OnlineDevices(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	if s.online == nil || len(userIDs) == 0 {
		return map[uuid.UUID]int{}, nil
	}
	refs, err := s.repo.ActiveSubsByUsers(ctx, userIDs)
	if err != nil {
		return nil, subErr(err)
	}
	if len(refs) == 0 {
		return map[uuid.UUID]int{}, nil
	}
	ids := make([]uuid.UUID, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	counts, err := s.online.OnlineDeviceCounts(ctx, ids)
	if err != nil {
		// 与后台详情同口径：在线计数读不到时全部按 0 排，不让用户列表整页报错
		plog.From(ctx).Warn("读取在线设备数失败，按 0 排序", zap.Error(err))
		return map[uuid.UUID]int{}, nil
	}
	out := make(map[uuid.UUID]int)
	for _, r := range refs {
		if n := counts[r.ID]; n > 0 {
			out[r.UserID] += n
		}
	}
	return out, nil
}
