package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/google/uuid"
)

// lateCursor 是「迟到付款已转入余额」通知的游标名（notify_scan_cursors.name）。
const lateCursor = "late_applied"

// scanLate 按 (转入时间, 案 id) 游标翻一页（至多 scanBatch 件）已自动转入余额的迟到付款：给用户写「已转入余额」通知，
// 管理员群组配了就同时写一条管理员提醒（没有单独开关：这是一笔意外到账的钱，有人该知道）。写完推进游标，停机多久都不漏；
// 中途有一件写失败时游标只推进到它前面，下一轮从它重来（已写的靠去重键跳过）。还没有游标时从 paidLookback 之前开始。
func (s *Service) scanLate(ctx context.Context, now time.Time) (int, error) {
	cur, ok, err := s.store.ScanCursor(ctx, lateCursor)
	if err != nil {
		return 0, err
	}
	if !ok {
		cur = repo.ScanCursor{At: now.Add(-paidLookback)}
	}
	late, err := s.payments.LateAppliedForNotify(ctx, cur.At, cur.ID, scanBatch)
	if err != nil || len(late) == 0 {
		return 0, err
	}

	var emails map[uuid.UUID]string
	adminChatID, adminOK, err := s.adminChat(ctx)
	if err != nil {
		return 0, err
	}
	if adminOK {
		uids := make([]uuid.UUID, len(late))
		for i, c := range late {
			uids[i] = c.UserID
		}
		if emails, err = s.dir.Emails(ctx, uids); err != nil {
			return 0, err
		}
	} else {
		adminChatID = 0
	}

	items := make([]scanItem, len(late))
	for i, c := range late {
		amount := lateAmount(c)
		items[i] = scanItem{
			UserID: c.UserID,
			Code:   TemplateLateApplied,
			Vars:   map[string]string{"order_no": c.OrderNo, "amount": amount},
			Key:    "late-applied:" + c.CaseID.String(),
		}
		if adminChatID != 0 {
			items[i].Admin = &adminNotice{
				Code:    TemplateAdminLateApplied,
				Vars:    map[string]string{"order_no": c.OrderNo, "amount": amount, "email": maskEmail(emails[c.UserID])},
				Key:     "admin-late-applied:" + c.CaseID.String(),
				AboutID: c.UserID,
			}
		}
	}
	written, done, werr := s.writeScanItems(ctx, items, adminChatID)
	if last := done - 1; last >= 0 {
		next := repo.ScanCursor{At: late[last].ResolvedAt, ID: late[last].CaseID}
		if err := s.store.SetScanCursor(ctx, lateCursor, next); err != nil {
			return written, err
		}
	}
	return written, werr
}

// lateAmount 是通知里的金额：两位小数加「 元」，与收款提醒同格式。
func lateAmount(c paymentsvc.LateAppliedNotice) string {
	return c.Amount.StringFixed(2) + " 元"
}
