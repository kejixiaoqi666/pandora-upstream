package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/google/uuid"
)

// lateHeldCursor 是「到账待处理」管理员提醒的游标名（notify_scan_cursors.name）。
const lateHeldCursor = "late_held"

// lateHeldAfter 是到账后等多久还没被处理才提醒：自动处理（转入余额、按原单重买）都在到账的同一事务里，
// 留下来的多半要人工；等 5 分钟给正在后台处理的人留余地，免得刚点完就收到提醒。
const lateHeldAfter = 5 * time.Minute

// lateKindText 是提醒里「原因」一栏，与后台「待处理到账」的种类名一致（前端 billing/arrears.ts 的 LATE_KIND_LABELS）。
var lateKindText = map[paymentsvc.CaseKind]string{
	paymentsvc.CaseReleasedOrder:          "订单取消后到账",
	paymentsvc.CaseExcessCapture:          "超额扣款",
	paymentsvc.CaseIneligibleSubscription: "订阅已结束后到账",
	paymentsvc.CaseArchivedPlan:           "套餐归档后到账",
	paymentsvc.CaseRefundBeforeSuccess:    "退款通知先于付款到账",
}

// scanLateHeld 按 (到账时间, 案 id) 游标翻一页（至多 scanBatch 件）到账满 lateHeldAfter、此刻仍挂着的案，
// 只给管理员群组写提醒（用户那边下单页与订单页已经显示「款项单独记着，等人工处理」）。
// 游标只走过已满 5 分钟的案：没满的留到下一轮；满之前就被处理掉的不再返回，也就不提醒。
// 第一次（还没有游标）从 paidLookback 之前开始，并把这个起点当场写进游标。
// 没配管理员群组时什么都不写、游标照样推进（与收款提醒关着时一样，事后再配不补发）。
func (s *Service) scanLateHeld(ctx context.Context, now time.Time) (int, error) {
	cur, ok, err := s.store.ScanCursor(ctx, lateHeldCursor)
	if err != nil {
		return 0, err
	}
	if !ok {
		// 起点当场落库：挂账案很少，游标可能长期没有案来推进；每轮重算下界的话，
		// 停机超过回看窗口后，期间挂上、仍没处理的案会落在下界之前，永远不提醒
		cur = repo.ScanCursor{At: now.Add(-paidLookback)}
		if err := s.store.SetScanCursor(ctx, lateHeldCursor, cur); err != nil {
			return 0, err
		}
	}
	held, err := s.payments.LateHeldForNotify(ctx, cur.At, cur.ID, now.Add(-lateHeldAfter), scanBatch)
	if err != nil || len(held) == 0 {
		return 0, err
	}
	advance := func(n int) error {
		if n <= 0 {
			return nil
		}
		last := held[n-1]
		return s.store.SetScanCursor(ctx, lateHeldCursor, repo.ScanCursor{At: last.ReceivedAt, ID: last.CaseID})
	}

	adminChatID, adminOK, err := s.adminChat(ctx)
	if err != nil {
		return 0, err
	}
	if !adminOK {
		return 0, advance(len(held))
	}
	uids := make([]uuid.UUID, len(held))
	for i, c := range held {
		uids[i] = c.UserID
	}
	emails, err := s.dir.Emails(ctx, uids)
	if err != nil {
		return 0, err
	}

	items := make([]scanItem, len(held))
	for i, c := range held {
		kind := lateKindText[paymentsvc.CaseKind(c.CaseKind)]
		if kind == "" {
			kind = c.CaseKind
		}
		key := "admin-late-held:" + c.CaseID.String()
		// Code 为空：只写管理员提醒的条目（writeScanItems 不给用户写通知）
		items[i] = scanItem{
			UserID: c.UserID,
			Key:    key,
			Admin: &adminNotice{
				Code: TemplateAdminLateHeld,
				Vars: map[string]string{
					"order_no": c.OrderNo,
					"amount":   c.Amount.StringFixed(2) + " 元",
					"email":    maskEmail(emails[c.UserID]),
					"kind":     kind,
				},
				Key:     key,
				AboutID: c.UserID,
			},
		}
	}
	written, done, werr := s.writeScanItems(ctx, items, adminChatID)
	if err := advance(done); err != nil {
		return written, err
	}
	return written, werr
}
