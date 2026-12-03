package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// 案件复核：管理员对一个被标记的账号建档，写下判断，随时存一份冻结的证据快照（带 SHA-256，可前后对比）。
// 建案、写备注、存快照、标记结论都不会动账号；停用与恢复是案件里单独的两个动作，走身份模块（自己写审计、吊销会话）。
// 结论 confirmed / false_positive 会同步成账号判定上的复核标记：误报 30 天内不再出现在待处理里。

// 案件状态。
const (
	CaseOpen          = "open"
	CaseConfirmed     = "confirmed"
	CaseFalsePositive = "false_positive"
	CaseClosed        = "closed"
)

// 审计动作名。
const (
	ActionCaseOpen     = "guard.case.open"
	ActionCaseUpdate   = "guard.case.update"
	ActionCaseSnapshot = "guard.case.snapshot"
	ActionCaseSuspend  = "guard.case.suspend"
	ActionCaseRestore  = "guard.case.restore"
	ActionVerdictMark  = "guard.verdict.review"
)

// falsePositiveFor 是误报标记的有效期。
const falsePositiveFor = 30 * 24 * time.Hour

// UseTx 接上事务管理器（建案与首份快照要在一个事务里）。
func (s *Service) UseTx(m *tx.Manager) { s.tx = m }

func (s *Service) inTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if s.tx == nil {
		return fn(ctx)
	}
	return s.tx.Do(ctx, fn)
}

// Case 是案件的对外视图。
type Case struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	Email     string
	Status    string
	Title     string
	Note      string
	OpenedAt  time.Time
	UpdatedAt time.Time
	ClosedAt  *time.Time
	Revision  int
	Snapshots int // 详情里才有
}

// Snapshot 是一份证据快照的对外视图。
type Snapshot struct {
	ID       uuid.UUID
	CaseID   uuid.UUID
	TakenAt  time.Time
	TakenBy  *uuid.UUID
	SHA256   string          // 十六进制
	Intact   bool            // 重新算的哈希与存的一致
	Evidence json.RawMessage // 规范化后的证据
}

func caseView(c model.Case, email string) Case {
	return Case{ID: c.ID, UserID: c.UserID, Email: email, Status: c.Status, Title: c.Title, Note: c.Note,
		OpenedAt: c.OpenedAt, UpdatedAt: c.UpdatedAt, ClosedAt: c.ClosedAt, Revision: c.Revision}
}

func mapCaseErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrCaseConflict):
		return errs.New(errs.Conflict)
	case errors.Is(err, repo.ErrCaseNotFound):
		return errs.New(errs.NotFound)
	}
	return err
}

func cleanTitleNote(title, note string) (string, string, error) {
	title, note = strings.TrimSpace(title), strings.TrimSpace(note)
	fields := map[string]string{}
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 {
		fields["title"] = "标题 1 到 200 字"
	}
	if utf8.RuneCountInString(note) > 4000 {
		fields["note"] = "备注最多 4000 字"
	}
	if len(fields) > 0 {
		return "", "", errs.Invalid(fields)
	}
	return title, note, nil
}

// OpenCase 为账号建案并存第一份快照；这个账号已有进行中的案件时回 409。
func (s *Service) OpenCase(ctx context.Context, userID uuid.UUID, title, note string) (Case, error) {
	title, note, err := cleanTitleNote(title, note)
	if err != nil {
		return Case{}, err
	}
	var created model.Case
	err = s.inTx(ctx, func(ctx context.Context) error {
		c := model.Case{UserID: userID, Status: CaseOpen, Title: title, Note: note}
		if p, ok := authn.From(ctx); ok {
			id := p.UserID
			c.OpenedBy = &id
		}
		if _, err := s.repo.CreateCase(ctx, &c); err != nil {
			return mapCaseErr(err)
		}
		if err := s.snapshotLocked(ctx, c.ID, userID); err != nil {
			return err
		}
		created = c
		rid := c.ID
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionCaseOpen, ResourceType: "guard_case", ResourceID: &rid, Data: map[string]any{"user_id": userID.String(), "title": title}})
	})
	if err != nil {
		return Case{}, err
	}
	return s.caseWithEmail(ctx, created), nil
}

func (s *Service) caseWithEmail(ctx context.Context, c model.Case) Case {
	return caseView(c, s.emailOf(ctx, c.UserID))
}

func (s *Service) emailOf(ctx context.Context, id uuid.UUID) string {
	if s.dir == nil {
		return ""
	}
	m, err := s.dir.Emails(ctx, []uuid.UUID{id})
	if err != nil {
		return ""
	}
	return m[id]
}

// ListCases 分页列案件（最近动过的在前）。
func (s *Service) ListCases(ctx context.Context, status string, userID *uuid.UUID, limit, offset int) ([]Case, int64, error) {
	rows, total, err := s.repo.ListCases(ctx, repo.CaseFilter{Status: status, UserID: userID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	emails := s.emailsOf(ctx, caseUserIDs(rows))
	out := make([]Case, 0, len(rows))
	for _, c := range rows {
		out = append(out, caseView(c, emails[c.UserID]))
	}
	return out, total, nil
}

func caseUserIDs(rows []model.Case) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, c := range rows {
		ids = append(ids, c.UserID)
	}
	return ids
}

func (s *Service) emailsOf(ctx context.Context, ids []uuid.UUID) map[uuid.UUID]string {
	if s.dir == nil || len(ids) == 0 {
		return map[uuid.UUID]string{}
	}
	m, err := s.dir.Emails(ctx, ids)
	if err != nil {
		return map[uuid.UUID]string{}
	}
	return m
}

// CaseDetail 是案件加它的全部快照。
type CaseDetail struct {
	Case      Case
	Snapshots []Snapshot
}

// GetCase 读案件详情；快照里的证据一并带出，并重算哈希核对。
func (s *Service) GetCase(ctx context.Context, id uuid.UUID) (CaseDetail, error) {
	c, err := s.repo.CaseByID(ctx, id)
	if err != nil {
		return CaseDetail{}, mapCaseErr(err)
	}
	snaps, err := s.repo.SnapshotsOf(ctx, id)
	if err != nil {
		return CaseDetail{}, err
	}
	out := CaseDetail{Case: s.caseWithEmail(ctx, *c)}
	out.Case.Snapshots = len(snaps)
	for _, sn := range snaps {
		out.Snapshots = append(out.Snapshots, snapshotView(sn))
	}
	return out, nil
}

func snapshotView(sn model.CaseSnapshot) Snapshot {
	canon, sum := canonicalEvidence([]byte(sn.Evidence))
	return Snapshot{ID: sn.ID, CaseID: sn.CaseID, TakenAt: sn.TakenAt, TakenBy: sn.TakenBy,
		SHA256: hexOf(sn.SHA256), Intact: string(sum) == string(sn.SHA256), Evidence: canon}
}

// canonicalEvidence 把证据整理成规范形式（键排序、无多余空白）并算 SHA-256：库里的 jsonb 会重排键，所以哈希只认这个形式。
func canonicalEvidence(raw []byte) (json.RawMessage, []byte) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw, nil
	}
	canon, err := json.Marshal(v)
	if err != nil {
		return raw, nil
	}
	sum := sha256.Sum256(canon)
	return canon, sum[:]
}

// UpdateCaseInput 是改案件的入参：标题、备注、状态都可选，Revision 必填（别人刚改过会回 409）。
type UpdateCaseInput struct {
	Revision int
	Title    *string
	Note     *string
	Status   *string
}

// UpdateCase 改案件的标题、备注或状态。结论（confirmed / false_positive）同步成账号判定上的复核标记；
// 重新打开（open）会去掉标记。
func (s *Service) UpdateCase(ctx context.Context, id uuid.UUID, in UpdateCaseInput) (Case, error) {
	var out model.Case
	err := s.inTx(ctx, func(ctx context.Context) error {
		cur, err := s.repo.CaseByID(ctx, id)
		if err != nil {
			return mapCaseErr(err)
		}
		title, note := cur.Title, cur.Note
		if in.Title != nil {
			title = *in.Title
		}
		if in.Note != nil {
			note = *in.Note
		}
		if title, note, err = cleanTitleNote(title, note); err != nil {
			return err
		}
		updates := map[string]any{"title": title, "note": note}
		status := cur.Status
		if in.Status != nil {
			switch *in.Status {
			case CaseOpen, CaseConfirmed, CaseFalsePositive, CaseClosed:
			default:
				return errs.Invalid(map[string]string{"status": "状态只能是 open、confirmed、false_positive、closed"})
			}
			status = *in.Status
		}
		updates["status"] = status
		if status == CaseOpen {
			updates["closed_at"] = nil
		} else if cur.ClosedAt == nil {
			updates["closed_at"] = s.clock()
		}
		if err := s.repo.UpdateCase(ctx, id, in.Revision, updates); err != nil {
			return mapCaseErr(err)
		}
		if status != cur.Status {
			if err := s.syncReview(ctx, cur.UserID, status); err != nil {
				return err
			}
		}
		rid := id
		if err := s.audit.Write(ctx, auditsvc.Event{Action: ActionCaseUpdate, ResourceType: "guard_case", ResourceID: &rid, Data: map[string]any{
			"user_id": cur.UserID.String(), "status_before": cur.Status, "status_after": status,
		}}); err != nil {
			return err
		}
		fresh, err := s.repo.CaseByID(ctx, id)
		if err != nil {
			return mapCaseErr(err)
		}
		out = *fresh
		return nil
	})
	if err != nil {
		return Case{}, err
	}
	return s.caseWithEmail(ctx, out), nil
}

// syncReview 把案件结论同步到账号判定的复核标记。
func (s *Service) syncReview(ctx context.Context, userID uuid.UUID, status string) error {
	now := s.clock()
	switch status {
	case CaseConfirmed:
		_, err := s.repo.MarkReview(ctx, userID, CaseConfirmed, now, now.Add(100*365*24*time.Hour))
		return err
	case CaseFalsePositive:
		_, err := s.repo.MarkReview(ctx, userID, CaseFalsePositive, now, now.Add(falsePositiveFor))
		return err
	case CaseOpen:
		return s.repo.ClearReview(ctx, userID)
	}
	return nil
}

// AddSnapshot 给案件再存一份当前证据的快照。
func (s *Service) AddSnapshot(ctx context.Context, caseID uuid.UUID) (Snapshot, error) {
	var out model.CaseSnapshot
	err := s.inTx(ctx, func(ctx context.Context) error {
		c, err := s.repo.CaseByID(ctx, caseID)
		if err != nil {
			return mapCaseErr(err)
		}
		if err := s.snapshotLocked(ctx, caseID, c.UserID); err != nil {
			return err
		}
		snaps, err := s.repo.SnapshotsOf(ctx, caseID)
		if err != nil || len(snaps) == 0 {
			return err
		}
		out = snaps[0]
		rid := caseID
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionCaseSnapshot, ResourceType: "guard_case", ResourceID: &rid, Data: map[string]any{"user_id": c.UserID.String()}})
	})
	if err != nil {
		return Snapshot{}, err
	}
	return snapshotView(out), nil
}

// SnapshotDiff 是两份快照的差异：只列有变化的键。
type SnapshotDiff struct {
	A, B    Snapshot
	Changes []DiffEntry
}

// DiffEntry 是一处差异：点号连接的路径、旧值、新值（任一边没有就是 null）。
type DiffEntry struct {
	Path string
	From json.RawMessage
	To   json.RawMessage
}

// CompareSnapshots 比较案件里的两份快照（a 旧 b 新）。
func (s *Service) CompareSnapshots(ctx context.Context, caseID, a, b uuid.UUID) (SnapshotDiff, error) {
	sa, err := s.repo.SnapshotByID(ctx, caseID, a)
	if err != nil {
		return SnapshotDiff{}, mapCaseErr(err)
	}
	sb, err := s.repo.SnapshotByID(ctx, caseID, b)
	if err != nil {
		return SnapshotDiff{}, mapCaseErr(err)
	}
	va, vb := snapshotView(*sa), snapshotView(*sb)
	var ja, jb any
	_ = json.Unmarshal(va.Evidence, &ja)
	_ = json.Unmarshal(vb.Evidence, &jb)
	return SnapshotDiff{A: va, B: vb, Changes: diffJSON("", ja, jb)}, nil
}

// SuspendFromCase 在案件里停用账号（原因选填，走身份模块：写审计、吊销会话）。
func (s *Service) SuspendFromCase(ctx context.Context, caseID uuid.UUID, reason string) error {
	return s.caseAction(ctx, caseID, ActionCaseSuspend, func(ctx context.Context, c *model.Case) error {
		return s.actions.Suspend(ctx, c.UserID, reason)
	}, map[string]any{"reason": reason})
}

// RestoreFromCase 在案件里恢复账号。
func (s *Service) RestoreFromCase(ctx context.Context, caseID uuid.UUID) error {
	return s.caseAction(ctx, caseID, ActionCaseRestore, func(ctx context.Context, c *model.Case) error {
		return s.actions.Restore(ctx, c.UserID)
	}, nil)
}

// caseAction 在案件里对账号做一个动作并留案件侧的审计。动作（身份模块改状态，它自己也开事务）与这条审计同一个事务：
// 审计写不进去，账号状态也不变，不会出现「账号停了、案件里查不到是谁在哪个案件里停的」。
func (s *Service) caseAction(ctx context.Context, caseID uuid.UUID, action string, do func(context.Context, *model.Case) error, data map[string]any) error {
	if s.actions == nil {
		return errs.New(errs.Unavailable)
	}
	c, err := s.repo.CaseByID(ctx, caseID)
	if err != nil {
		return mapCaseErr(err)
	}
	if data == nil {
		data = map[string]any{}
	}
	data["user_id"] = c.UserID.String()
	rid := caseID
	return s.inTx(ctx, func(ctx context.Context) error {
		if err := do(ctx, c); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: action, ResourceType: "guard_case", ResourceID: &rid, Data: data})
	})
}
