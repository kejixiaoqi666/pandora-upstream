package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/repo"
	"github.com/google/uuid"
)

// lateHeldCursor 是「到账待处理」管理员提醒的游标名（notify_scan_cursors.name）。
const lateHeldCursor = "late_held"

// lateHeldAfter 是到账后等多久还没被处理才提醒：自动处理（转入余额、按原单重买）都在到账的同一事务里，
// 留着的多半要人工；等 5 分钟给后台当场处理的人留余地，免得刚点完就收到提醒（学 GVBoard，12-18）。
const lateHeldAfter = 5 * time.Minute

// lateKindText 是提醒里「原因」一栏，与后台「待处理到账」的种类名一致（frontend billing/arrears.ts 的 LATE_KIND_LABELS）。
var lateKindText = map[string]string{
	"released_order":          "订单取消后到账",
	"excess_capture":          "超额扣款",
	"ineligible_subscription": "订阅已结束后到账",
	"archived_plan":           "套餐归档后到账",
	"refund_before_success":   "退款通知先于付款到账",
}

// scanLateHeld 按 (到账时间, 案 id) 游标翻一页（至多 scanBatch 件）到账满 lateHeldAfter、此刻仍挂着的案，
// 只给管理员群组写提醒（不给用户写：用户那边下单页与订单页已经显示「款项单独记着，等人工处理」）。
// 没配管理员群组时什么都不写、游标照样推进（与收款提醒关着时一样，事后再配不补发）。
// 游标只走过已满 5 分钟的案：还没满的排在后面，下一轮再看；满之前就被处理掉的不再返回，也就不提醒。
func (s *Service) scanLateHeld(ctx context.Context, now time.Time) (int, error) {
	cur, ok, err := s.store.ScanCursor(ctx, lateHeldCursor)
	if err != nil {
		return 0, err
	}
	if !ok {
		cur = repo.ScanCursor{At: now.Add(-paidLookback)}
	}
	held, err := s.payments.LateHeldForNotify(ctx, cur.At, cur.ID, now.Add(-lateHeldAfter), scanBatch)
	if err != nil || len(held) == 0 {
		return 0, err
	}

	adminChatID, adminOK, err := s.adminChat(ctx)
	if err != nil {
		return 0, err
	}
	var emails map[uuid.UUID]string
	if adminOK {
		uids := make([]uuid.UUID, len(held))
		for i, c := range held {
			uids[i] = c.UserID
		}
		if emails, err = s.dir.Emails(ctx, uids); err != nil {
			return 0, err
		}
	} else {
		adminChatID = 0
	}

	items := make([]scanItem, len(held))
	for i, c := range held {
		kind := lateKindText[c.CaseKind]
		if kind == "" {
			kind = c.CaseKind
		}
		// Code 为空：只写管理员提醒的条目（writeScanItems 不给用户写通知）
		items[i] = scanItem{UserID: c.UserID, Key: "admin-late-held:" + c.CaseID.String()}
		if adminChatID != 0 {
			items[i].Admin = &adminNotice{
				Code: TemplateAdminLateHeld,
				Vars: map[string]string{
					"order_no": c.OrderNo, "amount": c.Amount.StringFixed(2) + " 元",
					"email": maskEmail(emails[c.UserID]), "kind": kind,
				},
				Key:     "admin-late-held:" + c.CaseID.String(),
				AboutID: c.UserID,
			}
		}
	}
	written, done, werr := s.writeScanItems(ctx, items, adminChatID)
	if last := done - 1; last >= 0 {
		next := repo.ScanCursor{At: held[last].ReceivedAt, ID: held[last].CaseID}
		if err := s.store.SetScanCursor(ctx, lateHeldCursor, next); err != nil {
			return written, err
		}
	}
	return written, werr
}
