package service

// 分流规则审计（pdnd 批 1e，特性 audit_v1）：节点按（订阅, 审计编号）计命中次数，面板按（服务器, report_id）去重后累加进日汇总。
// 只有编号与次数，不收访问目标；审计名由分流规则保存时登记（EnsureAuditNames），编号稳定。

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/access/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 审计的上限与保留期。
const (
	// MaxAuditHits 是一份审计上报的条数上限（节点端一份至多 5000 条）。
	MaxAuditHits = 10000
	// MaxAuditNameLen 是审计名的最长字符数（与库里 CHECK 一致）。
	MaxAuditNameLen = 32
	// MaxAuditDays 是审计读取最多覆盖的天数（与日汇总保留期一致）。
	MaxAuditDays = 90
	// AuditTopN 是安全中心每个审计名列出的订阅数。
	AuditTopN = 10
	// AuditReportRetentionDays 是上报登记的保留期：只为去重，节点 2 分钟没 ack 就重发，35 天足够。
	AuditReportRetentionDays = 35
	// AuditDailyRetentionDays 是审计日汇总的保留期，与访问留证日汇总一致。
	AuditDailyRetentionDays = 90
	maxAuditReportID        = 64
)

// ErrAuditInvalid 表示审计上报本身不合规：不入账，也不必重发。
var ErrAuditInvalid = errors.New("access: 审计上报不合规")

// AuditHit 是节点上报的一条：某订阅命中某审计编号的次数。
type AuditHit struct {
	NodeUID int64
	AuditID int64
	Hits    uint64
}

// IngestAudit 按（服务器, report_id）幂等入账一份审计上报，命中累加进面板收到那天（UTC）的汇总。
// 已登记的 report_id（节点重发）直接返回；登记表里没有的审计编号丢弃；整份不合规返回 ErrAuditInvalid。
func (s *Service) IngestAudit(ctx context.Context, serverID uuid.UUID, reportID string, hits []AuditHit) error {
	if reportID == "" || len(reportID) > maxAuditReportID || len(hits) > MaxAuditHits {
		return ErrAuditInvalid
	}
	type key struct{ uid, id int64 }
	merged := map[key]int64{}
	for _, h := range hits {
		if h.NodeUID <= 0 || h.AuditID <= 0 || h.Hits == 0 || h.Hits > 1<<40 {
			continue // 单条不合规跳过，不拖累整份
		}
		merged[key{h.NodeUID, h.AuditID}] += int64(h.Hits)
	}
	rows := make([]repo.AuditRow, 0, len(merged))
	for k, n := range merged {
		rows = append(rows, repo.AuditRow{NodeUID: k.uid, AuditID: k.id, Hits: n})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].NodeUID != rows[j].NodeUID {
			return rows[i].NodeUID < rows[j].NodeUID
		}
		return rows[i].AuditID < rows[j].AuditID
	})
	now := s.now().UTC()
	return s.tx.Do(ctx, func(ctx context.Context) error {
		fresh, err := s.repo.InsertAuditReport(ctx, serverID, reportID, len(rows), now.Truncate(time.Microsecond))
		if err != nil || !fresh {
			return err
		}
		_, err = s.repo.UpsertAuditDaily(ctx, serverID, now.Format(time.DateOnly), rows)
		return err
	})
}

// CleanAuditName 规范审计名：去首尾空白；超长或含控制字符返回 false。空串合法（不审计）。
func CleanAuditName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxAuditNameLen || !utf8.ValidString(name) {
		return "", false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return name, true
}

// EnsureAuditNames 登记分流规则用到的审计名（不分大小写，已有的沿用原编号），返回 小写名 → 编号。
func (s *Service) EnsureAuditNames(ctx context.Context, names []string) (map[string]int64, error) {
	uniq := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		clean, ok := CleanAuditName(n)
		if !ok || clean == "" {
			return nil, errs.Invalid(map[string]string{"audit": "审计名最多 32 个字符，不能含控制字符"})
		}
		if k := strings.ToLower(clean); !seen[k] {
			seen[k] = true
			uniq = append(uniq, clean)
		}
	}
	rows, err := s.repo.EnsureAuditNames(ctx, uniq)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[strings.ToLower(r.Name)] = r.ID
	}
	return out, nil
}

// AuditNamesByID 按编号取审计名（分流规则回显用）。
func (s *Service) AuditNamesByID(ctx context.Context, ids []int64) (map[int64]string, error) {
	rows, err := s.repo.AuditNamesByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

// AuditDay 是某天某审计名的命中次数。
type AuditDay struct {
	Day  time.Time // UTC 零点
	Name string
	Hits int64
}

// AuditRule 是一个审计名在一段日子里的汇总；Top 是命中最多的订阅。
type AuditRule struct {
	Name string
	Hits int64
	UIDs int64
	Top  []AuditUIDHits
}

// AuditUIDHits 是一个订阅的命中次数。
type AuditUIDHits struct {
	NodeUID int64
	Hits    int64
}

// auditRange 把「最近 days 天（含今天，UTC）」换成起止日期；days 不合规回 422。
func (s *Service) auditRange(days int) (string, string, error) {
	if days < 1 || days > MaxAuditDays {
		return "", "", errs.Invalid(map[string]string{"days": "天数应在 1 到 90 之间"})
	}
	to := s.now().UTC()
	return to.AddDate(0, 0, -(days - 1)).Format(time.DateOnly), to.Format(time.DateOnly), nil
}

// AuditDaysForUIDs 读这些订阅最近 days 天每天每个审计名的命中（日期新到旧）。
func (s *Service) AuditDaysForUIDs(ctx context.Context, uids []int64, days int) ([]AuditDay, error) {
	from, to, err := s.auditRange(days)
	if err != nil {
		return nil, err
	}
	out := []AuditDay{}
	if len(uids) == 0 {
		return out, nil
	}
	rows, err := s.repo.AuditDaysForUIDs(ctx, uids, from, to)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, AuditDay{Day: r.Day.UTC(), Name: r.Name, Hits: r.Hits})
	}
	return out, nil
}

// AuditRules 读最近 days 天每个审计名的总命中、涉及订阅数与命中最多的 AuditTopN 个订阅（命中多的审计名在前）。
func (s *Service) AuditRules(ctx context.Context, days int) ([]AuditRule, error) {
	from, to, err := s.auditRange(days)
	if err != nil {
		return nil, err
	}
	rules, err := s.repo.AuditRules(ctx, from, to)
	if err != nil {
		return nil, err
	}
	top, err := s.repo.AuditTop(ctx, from, to, AuditTopN)
	if err != nil {
		return nil, err
	}
	byID := map[int64][]AuditUIDHits{}
	for _, t := range top {
		byID[t.AuditID] = append(byID[t.AuditID], AuditUIDHits{NodeUID: t.NodeUID, Hits: t.Hits})
	}
	out := make([]AuditRule, 0, len(rules))
	for _, r := range rules {
		tops := byID[r.AuditID]
		if tops == nil {
			tops = []AuditUIDHits{}
		}
		out = append(out, AuditRule{Name: r.Name, Hits: r.Hits, UIDs: r.UIDs, Top: tops})
	}
	return out, nil
}
