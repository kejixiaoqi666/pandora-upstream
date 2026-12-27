package service

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 后台列表的分页上限。
const adminPageMax = 100

// ApplicationPage 是后台申请列表的一页。
type ApplicationPage struct {
	Items   []ApplicationView
	Total   int64
	Pending int64
}

// PendingApplicationCount 数待审申请，给看板「需要处理」与侧栏角标用；与申请列表里的待审总数同口径。
func (s *Service) PendingApplicationCount(ctx context.Context) (int64, error) {
	return s.repo.PendingApplications(ctx)
}

// AdminApplications 列分销申请（新的在前），带申请人邮箱与待审总数。status 为空是全部。
func (s *Service) AdminApplications(ctx context.Context, status string, limit, offset int) (ApplicationPage, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return ApplicationPage{}, err
	}
	switch status {
	case "", AppPending, AppApproved, AppRejected:
	default:
		return ApplicationPage{}, errs.Invalid(map[string]string{"status": "状态只能是 pending、approved、rejected"})
	}
	rows, total, err := s.repo.Applications(ctx, repo.ApplicationFilter{Status: status, Limit: clampPage(limit), Offset: max(offset, 0)})
	if err != nil {
		return ApplicationPage{}, err
	}
	pending, err := s.repo.PendingApplications(ctx)
	if err != nil {
		return ApplicationPage{}, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, a.UserID)
	}
	emails, err := s.users.Emails(ctx, ids)
	if err != nil {
		return ApplicationPage{}, err
	}
	out := ApplicationPage{Items: make([]ApplicationView, 0, len(rows)), Total: total, Pending: pending}
	for _, a := range rows {
		v := toApplicationView(a)
		v.Email = emails[a.UserID]
		out.Items = append(out.Items, v)
	}
	return out, nil
}

// ApproveInput 是通过申请时一并定的条件：nil 的项跟后台统一值（统一值以后改了跟着变）。
type ApproveInput struct {
	// DiscountBP 是专属折扣（万分比），范围见 ownDiscountProblem；比当时的统一折扣更优惠时要 ConfirmAboveUnified
	DiscountBP *int
	// DailyLimit 是专属每天上限（份）：1 到 settings 的 ResellerDailyLimitMax，与统一上限同口径
	DailyLimit *int
	// ConfirmAboveUnified 是管理员确认了「专属折扣比统一折扣更优惠」（见 aboveUnified）
	ConfirmAboveUnified bool
}

// Approve 通过一条待审申请：申请改 approved，建（或恢复）分销商，专属折扣与每天上限按 in 写。
func (s *Service) Approve(ctx context.Context, id uuid.UUID, in ApproveInput) error {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return err
	}
	fields := map[string]string{}
	if in.DiscountBP != nil {
		if problem := ownDiscountProblem(*in.DiscountBP); problem != "" {
			fields["discount_bp"] = problem
		}
	}
	if in.DailyLimit != nil && (*in.DailyLimit < 1 || *in.DailyLimit > settingssvc.ResellerDailyLimitMax) {
		fields["daily_limit"] = dailyLimitProblem
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		a, err := s.lockPending(ctx, id)
		if err != nil {
			return err
		}
		if deleted, err := s.users.IsDeleted(ctx, a.UserID); err != nil {
			return err
		} else if deleted {
			return errs.Newf(errs.Conflict, "账号已注销")
		}
		// 确认放在「申请不存在 / 已审核过 / 已注销」之后：那几种先说，免得先让管理员确认一个反正通不过的申请
		audit := map[string]any{}
		if in.DiscountBP != nil {
			if err := s.aboveUnified(ctx, *in.DiscountBP, in.ConfirmAboveUnified, audit); err != nil {
				return err
			}
		}
		now := s.clock()
		if ok, err := s.repo.ReviewApplication(ctx, a.ID, AppApproved, p.UserID, now, nil); err != nil {
			return err
		} else if !ok {
			return errNotPending
		}
		if err := s.repo.UpsertReseller(ctx, a.UserID, p.UserID, now, in.DiscountBP, in.DailyLimit); err != nil {
			return err
		}
		audit["user_id"], audit["discount_bp"], audit["daily_limit"] = a.UserID.String(), in.DiscountBP, in.DailyLimit
		return s.writeAudit(ctx, ActionApproved, resourceApplication, a.ID, audit)
	})
}

// Reject 驳回一条待审申请；原因选填（≤200 字），给申请人看。
func (s *Service) Reject(ctx context.Context, id uuid.UUID, reason string) error {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > rejectMaxLen || hasControl(reason, '\n') {
		return errs.Invalid(map[string]string{"reason": "原因最多 200 个字"})
	}
	var reasonPtr *string
	if reason != "" {
		reasonPtr = &reason
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		a, err := s.lockPending(ctx, id)
		if err != nil {
			return err
		}
		if ok, err := s.repo.ReviewApplication(ctx, a.ID, AppRejected, p.UserID, s.clock(), reasonPtr); err != nil {
			return err
		} else if !ok {
			return errNotPending
		}
		return s.writeAudit(ctx, ActionRejected, resourceApplication, a.ID, map[string]any{"user_id": a.UserID.String(), "reason": reason})
	})
}

// lockPending 锁住一条申请，必须还是待审。
func (s *Service) lockPending(ctx context.Context, id uuid.UUID) (model.Application, error) {
	a, ok, err := s.repo.LockApplication(ctx, id)
	if err != nil {
		return model.Application{}, err
	}
	if !ok {
		return model.Application{}, errs.New(errs.NotFound)
	}
	if a.Status != AppPending {
		return model.Application{}, errNotPending
	}
	return a, nil
}

// ResellerView 是后台分销商列表的一行。
type ResellerView struct {
	UserID    uuid.UUID
	Email     string
	Status    string
	BrandName string
	// TelegramURL 是分销商自己填的 TG 群链接（导入页「一键加入 TG 群」），空串 = 没填
	TelegramURL string
	// TelegramLabel 是分销商自己填的加群按钮文字，空串 = 用缺省文字
	TelegramLabel string
	// RenewURL 是分销商自己填的续费链接（导入页「去续费」），空串 = 没填
	RenewURL string
	// CustomLines 是分销商自己填的自定义线路（他卖出的订阅里的占位节点），空 = 没填
	CustomLines []string
	// Tagline、Intro 是分销商自己填的品牌简介与介绍（导入页显示），空串 = 没填
	Tagline, Intro string
	Note           string
	// DiscountBP 是专属折扣；nil = 跟统一折扣（后台页面另读分销设置显示统一值）
	DiscountBP *int
	// DailyLimit 是专属每天上限；nil = 跟统一上限
	DailyLimit *int
	ApprovedAt time.Time
	// Sales 是他卖出的份数与带来的收入：累计（All）与本月（Month，站点时区）
	Sales struct{ All, Month SalesTotals }
}

// SalesTotals 是一段时间里分销商卖出的份数（开通、续费）与带来的收入：花费是付给平台的余额，退回是销毁退给他的，
// 实收 = 花费 − 退回（按退款时刻计入那一段，所以某一段可以是负的）。
type SalesTotals struct {
	Opened, Renewed int
	Spent, Refunded decimal.Decimal
}

// ResellerPage 是后台分销商列表的一页。
type ResellerPage struct {
	Items []ResellerView
	Total int64
}

// AdminResellers 列分销商（新通过的在前），带邮箱。status 为空是全部。
func (s *Service) AdminResellers(ctx context.Context, status string, limit, offset int) (ResellerPage, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return ResellerPage{}, err
	}
	switch status {
	case "", StatusActive, StatusSuspended:
	default:
		return ResellerPage{}, errs.Invalid(map[string]string{"status": "状态只能是 active、suspended"})
	}
	rows, total, err := s.repo.Resellers(ctx, repo.ResellerFilter{Status: status, Limit: clampPage(limit), Offset: max(offset, 0)})
	if err != nil {
		return ResellerPage{}, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, m := range rows {
		ids = append(ids, m.UserID)
	}
	emails, err := s.users.Emails(ctx, ids)
	if err != nil {
		return ResellerPage{}, err
	}
	sales, err := s.salesOf(ctx, ids)
	if err != nil {
		return ResellerPage{}, err
	}
	out := ResellerPage{Items: make([]ResellerView, 0, len(rows)), Total: total}
	for _, m := range rows {
		out.Items = append(out.Items, ResellerView{
			UserID: m.UserID, Email: emails[m.UserID], Status: m.Status, BrandName: m.BrandName, TelegramURL: m.TelegramURL, TelegramLabel: m.TelegramLabel, RenewURL: m.RenewURL, CustomLines: m.CustomLines, Note: m.Note,
			Tagline: m.Tagline, Intro: m.Intro,
			DiscountBP: m.DiscountBP, DailyLimit: m.DailyLimit, ApprovedAt: m.ApprovedAt,
		})
		v := &out.Items[len(out.Items)-1]
		v.Sales.All, v.Sales.Month = zeroSales(), zeroSales()
		if t, ok := sales[m.UserID]; ok {
			v.Sales.All = SalesTotals{Opened: t.Opened, Renewed: t.Renewed, Spent: t.Spent, Refunded: t.Refunded}
			v.Sales.Month = SalesTotals{Opened: t.SinceOpened, Renewed: t.SinceRenewed, Spent: t.SinceSpent, Refunded: t.SinceRefunded}
		}
	}
	return out, nil
}

func zeroSales() SalesTotals { return SalesTotals{Spent: decimal.Zero, Refunded: decimal.Zero} }

// salesOf 一次取这一页分销商的累计与本月（站点时区的本月 1 日零点起）销售汇总。
func (s *Service) salesOf(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]ordersvc.ResellerTotal, error) {
	loc, err := s.siteLocation(ctx)
	if err != nil {
		return nil, err
	}
	now := s.clock().In(loc)
	rows, err := s.orders.ResellerTotals(ctx, ids, time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc))
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]ordersvc.ResellerTotal, len(rows))
	for _, r := range rows {
		out[r.UserID] = r
	}
	return out, nil
}

// DiscountUpdate 是改专属折扣：BP 为 nil 是改回跟统一折扣。
type DiscountUpdate struct {
	BP *int
}

// DailyLimitUpdate 是改专属每天上限：N 为 nil 是改回跟统一上限。
type DailyLimitUpdate struct {
	N *int
}

// dailyLimitProblem 是专属每天上限超范围时的字段错误，与统一上限同口径。
var dailyLimitProblem = "每天上限要在 1 到 " + strconv.Itoa(settingssvc.ResellerDailyLimitMax) + " 份之间，留空跟统一上限"

// ownDiscountProblem 校验专属折扣的范围（万分比），通过申请与后台手动改同一个口径：0（不打折，按零售价）到 ResellerDiscountBPMax
// （与 00150 的 CHECK、统一折扣的上限同值）。下限 0：负数等于让分销商比零售价多付。合法回空串。
// 可以比统一折扣更优惠（用户 12-01 改第 71 项），但要管理员确认，见 aboveUnified。
func ownDiscountProblem(bp int) string {
	if bp < 0 || bp > settingssvc.ResellerDiscountBPMax {
		return "折扣要在 0 到 " + bpPercent(settingssvc.ResellerDiscountBPMax) + "% 之间"
	}
	return ""
}

// errAboveUnifiedReason 是「比统一折扣更优惠、还没确认」的 409 的 fields.reason；前端据此弹确认框。
const errAboveUnifiedReason = "discount_above_unified"

// aboveUnified 比当时的统一折扣：专属折扣 bp 比它更优惠又没确认，回 409（fields 带 reason 与当时的统一折扣 unified_discount_bp，
// 前端拿它弹窗）；确认了往 audit 里记当时的统一折扣与「比统一更优惠、已确认」。不比统一更优惠时什么也不记。
// 统一折扣现读不加锁（用户 12-01 定）：校验与写入之间被改，最多让提示里的统一折扣旧一点，保存的专属折扣照样生效。
func (s *Service) aboveUnified(ctx context.Context, bp int, confirmed bool, audit map[string]any) error {
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return err
	}
	if bp <= cfg.DiscountBP {
		return nil
	}
	if !confirmed {
		return &errs.Error{
			Code:    errs.Conflict,
			Message: "专属折扣比统一折扣（" + bpPercent(cfg.DiscountBP) + "%）更优惠，确认后再保存",
			Fields:  map[string]string{"reason": errAboveUnifiedReason, "unified_discount_bp": strconv.Itoa(cfg.DiscountBP)},
		}
	}
	audit["unified_discount_bp"] = cfg.DiscountBP
	audit["above_unified_confirmed"] = true
	return nil
}

// bpPercent 把万分比写成百分数（2000 → "20"，1250 → "12.5"），给错误提示用。
func bpPercent(bp int) string {
	return strconv.FormatFloat(float64(bp)/100, 'f', -1, 64)
}

// ResellerUpdate 是后台改一位分销商：nil 的项不改。
type ResellerUpdate struct {
	Status     *string
	Note       *string
	Discount   *DiscountUpdate
	DailyLimit *DailyLimitUpdate
	// ClearTelegram 是清掉分销商填的 TG 群链接与按钮文字（不合适的群，导入页随即不再显示）；后台只能清，不能代填
	ClearTelegram bool
	// ClearRenewURL 是清掉分销商填的续费链接（不合适的网址，导入页随即不再显示「去续费」）；同样只能清，不能代填
	ClearRenewURL bool
	// ClearIntro 是清掉分销商填的品牌简介与介绍（不合适的内容，导入页随即不再显示）；同样只能清，不能代填
	ClearIntro bool
	// CustomLines 是改分销商的自定义线路（空 = 清掉）；nil 是不改。后台能看、能改、能清（用户 12-11 定）
	CustomLines *[]string
	// ConfirmAboveUnified 是管理员确认了「专属折扣比统一折扣更优惠」（见 aboveUnified）
	ConfirmAboveUnified bool
}

// AdminUpdateReseller 暂停 / 恢复分销商、改后台备注、设专属折扣与每天上限、清掉 TG 群链接、改或清自定义线路；同值不写不审计。暂停后不能再开、续、换链接、销毁，已卖出的订阅照常能用。
// 专属折扣只影响之后的开通与续费，已付的单不动（销毁退款按当时实付算）；改成比统一折扣更优惠的要确认（aboveUnified）。
func (s *Service) AdminUpdateReseller(ctx context.Context, userID uuid.UUID, in ResellerUpdate) error {
	if _, err := adminPrincipal(ctx); err != nil {
		return err
	}
	if in.Status != nil && *in.Status != StatusActive && *in.Status != StatusSuspended {
		return errs.Invalid(map[string]string{"status": "状态只能是 active、suspended"})
	}
	if in.Discount != nil && in.Discount.BP != nil {
		if problem := ownDiscountProblem(*in.Discount.BP); problem != "" {
			return errs.Invalid(map[string]string{"discount_bp": problem})
		}
	}
	if in.DailyLimit != nil && in.DailyLimit.N != nil && (*in.DailyLimit.N < 1 || *in.DailyLimit.N > settingssvc.ResellerDailyLimitMax) {
		return errs.Invalid(map[string]string{"daily_limit": dailyLimitProblem})
	}
	if in.CustomLines != nil {
		lines, err := customLines(*in.CustomLines, "custom_lines")
		if err != nil {
			return err
		}
		in.CustomLines = &lines
	}
	if in.Note != nil {
		n := strings.TrimSpace(*in.Note)
		if utf8.RuneCountInString(n) > noteMax || hasControl(n, '\n') {
			return errs.Invalid(map[string]string{"note": "备注最多 200 个字"})
		}
		in.Note = &n
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, userID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		cols := map[string]any{}
		if in.Status != nil && *in.Status != m.Status {
			cols["status"] = *in.Status
			if err := s.writeAudit(ctx, ActionStatusChanged, resourceUser, userID, map[string]any{"before": m.Status, "after": *in.Status}); err != nil {
				return err
			}
		}
		if in.Note != nil && *in.Note != m.Note {
			cols["note"] = *in.Note
			if err := s.writeAudit(ctx, ActionNoteChanged, resourceUser, userID, map[string]any{"before": m.Note, "after": *in.Note}); err != nil {
				return err
			}
		}
		if in.Discount != nil && !sameOptional(m.DiscountBP, in.Discount.BP) {
			// 只问改动：存量里比统一折扣更优惠的专属折扣原样提交（如只改每天上限时弹窗一并带回）不再要确认
			audit := map[string]any{"before": m.DiscountBP, "after": in.Discount.BP}
			if in.Discount.BP != nil {
				if err := s.aboveUnified(ctx, *in.Discount.BP, in.ConfirmAboveUnified, audit); err != nil {
					return err
				}
			}
			cols["discount_bp"] = in.Discount.BP
			if err := s.writeAudit(ctx, ActionDiscountChanged, resourceUser, userID, audit); err != nil {
				return err
			}
		}
		if in.DailyLimit != nil && !sameOptional(m.DailyLimit, in.DailyLimit.N) {
			cols["daily_limit"] = in.DailyLimit.N
			if err := s.writeAudit(ctx, ActionDailyLimitChanged, resourceUser, userID, map[string]any{"before": m.DailyLimit, "after": in.DailyLimit.N}); err != nil {
				return err
			}
		}
		// 按钮文字随链接一起清：清掉的可能正是文字不合适
		if in.ClearTelegram && (m.TelegramURL != "" || m.TelegramLabel != "") {
			cols["telegram_url"], cols["telegram_label"] = "", ""
			if err := s.writeAudit(ctx, ActionTelegramChanged, resourceUser, userID, map[string]any{
				"before": m.TelegramURL, "after": "", "label_before": m.TelegramLabel, "label_after": "",
			}); err != nil {
				return err
			}
		}
		if in.ClearRenewURL && m.RenewURL != "" {
			cols["renew_url"] = ""
			if err := s.writeAudit(ctx, ActionRenewURLChanged, resourceUser, userID, map[string]any{"before": m.RenewURL, "after": ""}); err != nil {
				return err
			}
		}
		if in.ClearIntro && (m.Tagline != "" || m.Intro != "") {
			cols["tagline"], cols["intro"] = "", ""
			if err := s.writeAudit(ctx, ActionIntroChanged, resourceUser, userID, map[string]any{
				"tagline_before": m.Tagline, "tagline_after": "", "intro_before": m.Intro, "intro_after": "",
			}); err != nil {
				return err
			}
		}
		if in.CustomLines != nil && !slices.Equal(m.CustomLines, *in.CustomLines) {
			if err := s.repo.SetCustomLines(ctx, userID, *in.CustomLines, s.clock()); err != nil {
				return err
			}
			if err := s.writeAudit(ctx, ActionCustomLinesChanged, resourceUser, userID, map[string]any{"before": m.CustomLines, "after": *in.CustomLines}); err != nil {
				return err
			}
		}
		if len(cols) == 0 {
			return nil
		}
		return s.repo.UpdateReseller(ctx, userID, cols, s.clock())
	})
}

// sameOptional 比两个专属值（折扣或上限；nil = 跟统一值，与任何数都不同）。
func sameOptional(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// clampPage 把每页条数收在 1–adminPageMax（缺省 20）。
func clampPage(limit int) int {
	if limit <= 0 {
		return 20
	}
	return min(limit, adminPageMax)
}
