package service

// 数据巡检「已确认」（迁移 00154）：管理员对一项正在报的检查点确认，记下此刻的违例数与样例。
// 之后每轮巡检结果没超出确认时的范围（ackCovers）就留着确认：不进后台「要处理」、不发告警；
// 超出（数变多，或冒出确认时没有的样例）或回到 0，巡检写结果时自然不带过去，确认就没了，下次要重新确认。

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/report/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 审计动作与对象类型（前端 security/audit-actions.ts 的 ACTION_NAMES 同步）。
const (
	ActionIntegrityAck     = "integrity.acked"
	ActionIntegrityUnack   = "integrity.unacked"
	ResourceIntegrityCheck = "integrity_check"
)

// ackCovers 判这一轮的结果是否还在 prev 的确认范围里：确认过、违例数不比确认时多、样例都在确认时的样例里。
// 样例最多 5 个：违例多于 5 个时只能比到前 5 个，排序变了也算超出（宁可多报一次）。
func ackCovers(prev model.IntegrityCheck, count int64, sample []string) bool {
	if prev.AckedAt == nil || count > prev.AckedCount {
		return false
	}
	var acked []string
	if err := json.Unmarshal([]byte(prev.AckedSample), &acked); err != nil {
		return false
	}
	for _, id := range sample {
		if !slices.Contains(acked, id) {
			return false
		}
	}
	return true
}

// AckIntegrity 把一项正在报的巡检标为已确认（确认到此刻的违例数与样例），审计 integrity.acked。
// 不认识的代号回 404；这一项此刻没有违例回 409；已经确认过的不重写、不重复审计。
func (s *Service) AckIntegrity(ctx context.Context, code string) error {
	return s.setIntegrityAck(ctx, code, true)
}

// UnackIntegrity 取消确认，这一项回到「要处理」；审计 integrity.unacked。没确认的不写、不审计。
func (s *Service) UnackIntegrity(ctx context.Context, code string) error {
	return s.setIntegrityAck(ctx, code, false)
}

func (s *Service) setIntegrityAck(ctx context.Context, code string, ack bool) error {
	known := slices.ContainsFunc(s.integrityChecks(), func(c integrityCheck) bool { return c.Code == code })
	if !known {
		return errs.New(errs.NotFound)
	}
	now := s.now()
	return s.tx.Do(ctx, func(ctx context.Context) error {
		row, found, err := s.repo.LockIntegrityCheck(ctx, code)
		if err != nil {
			return err
		}
		action := ActionIntegrityUnack
		var at *time.Time
		if ack {
			if !found || row.Count == 0 {
				return errs.Newf(errs.Conflict, "这一项现在没有违例，不用确认")
			}
			if row.AckedAt != nil {
				return nil
			}
			action, at = ActionIntegrityAck, &now
		} else if !found || row.AckedAt == nil {
			return nil
		}
		if err := s.repo.SetIntegrityAck(ctx, code, at); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       action,
			ResourceType: ResourceIntegrityCheck,
			Data:         map[string]any{"code": code, "count": row.Count},
		})
	})
}
