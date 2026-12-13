package service

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/tglink"
)

// 申请与品牌名的长度（与 00147 的 CHECK 一致）。
const (
	contactMax   = 100
	channelMax   = 500
	volumeMax    = 100
	brandMax     = 40
	noteMax      = 200
	rejectMaxLen = 200
	// 自定义线路最多几条、每条几个字（条数与 00228 的 CHECK 一致）
	customLinesMax   = 3
	customLineMaxLen = 30
)

// ApplicationView 是一条申请（用户端看自己最近一条，后台看列表）。
type ApplicationView struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	Email          string // 只在后台列表里填
	Contact        string
	Channel        string
	ExpectedVolume string
	Status         string
	RejectReason   string
	CreatedAt      time.Time
	ReviewedAt     *time.Time
}

// Me 是用户端「分销中心」的总览：开没开放、申请到哪一步、是不是分销商、折扣（分销商的是生效值：专属折扣优先）与每日上限、
// 今天还能开几份、余额、各状态份数。
type Me struct {
	Enabled     bool
	Application *ApplicationView
	// Status 为空是还不是分销商；否则 active / suspended
	Status    string
	BrandName string
	// TelegramURL 是分销商的 TG 群链接，空串 = 没填
	TelegramURL string
	// CustomLines 是分销商的自定义线路，空 = 没填
	CustomLines []string
	// Intro、About 是导入页上的简介与介绍，空串 = 没填
	Intro, About string
	DiscountBP   int
	DailyLimit   int
	Balance      decimal.Decimal
	Counts       subsvc.ResellerCounts
}

func toApplicationView(a model.Application) ApplicationView {
	v := ApplicationView{
		ID: a.ID, UserID: a.UserID, Contact: a.Contact, Channel: a.Channel, ExpectedVolume: a.ExpectedVolume,
		Status: a.Status, CreatedAt: a.CreatedAt, ReviewedAt: a.ReviewedAt,
	}
	if a.RejectReason != nil {
		v.RejectReason = *a.RejectReason
	}
	return v
}

// MyReseller 是用户端分销中心的总览。
func (s *Service) MyReseller(ctx context.Context) (Me, error) {
	p, err := principal(ctx)
	if err != nil {
		return Me{}, err
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return Me{}, err
	}
	out := Me{Enabled: cfg.Enabled, DiscountBP: cfg.DiscountBP, DailyLimit: cfg.DailyLimit, Balance: decimal.Zero}
	if a, ok, err := s.repo.LatestApplication(ctx, p.UserID); err != nil {
		return Me{}, err
	} else if ok {
		v := toApplicationView(a)
		out.Application = &v
	}
	m, ok, err := s.repo.Reseller(ctx, p.UserID, false)
	if err != nil {
		return Me{}, err
	}
	if !ok {
		return out, nil
	}
	// 分销商看到的是自己生效的折扣与每天上限（专属的优先），与开、续时扣钱、限量同一个口径
	out.Status, out.BrandName, out.DiscountBP, out.DailyLimit = m.Status, m.BrandName, discountOf(m, cfg), dailyLimitOf(m, cfg)
	out.TelegramURL, out.CustomLines = m.TelegramURL, m.CustomLines
	out.Intro, out.About = m.Intro, m.About
	if out.Balance, err = s.balances.Balance(ctx, p.UserID); err != nil {
		return Me{}, err
	}
	if out.Counts, err = s.subs.ResellerCountsOf(ctx, p.UserID); err != nil {
		return Me{}, err
	}
	return out, nil
}

// ApplyInput 是一次分销申请。
type ApplyInput struct {
	Contact        string
	Channel        string
	ExpectedVolume string
}

// Apply 提交分销申请（人工审核）：总开关开着、还不是分销商、没有待审的才收。
func (s *Service) Apply(ctx context.Context, in ApplyInput) (ApplicationView, error) {
	p, err := principal(ctx)
	if err != nil {
		return ApplicationView{}, err
	}
	in.Contact = strings.TrimSpace(in.Contact)
	in.Channel = strings.TrimSpace(in.Channel)
	in.ExpectedVolume = strings.TrimSpace(in.ExpectedVolume)
	fields := map[string]string{}
	if n := utf8.RuneCountInString(in.Contact); n < 1 || n > contactMax || hasControl(in.Contact) {
		fields["contact"] = "联系方式要填 1–100 个字"
	}
	if utf8.RuneCountInString(in.Channel) > channelMax || hasControl(in.Channel, '\n') {
		fields["channel"] = "销售渠道最多 500 个字"
	}
	if utf8.RuneCountInString(in.ExpectedVolume) > volumeMax || hasControl(in.ExpectedVolume) {
		fields["expected_volume"] = "预计销量最多 100 个字"
	}
	if len(fields) > 0 {
		return ApplicationView{}, errs.Invalid(fields)
	}
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return ApplicationView{}, err
	}
	if !cfg.Enabled {
		return ApplicationView{}, errDisabled
	}
	var out ApplicationView
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if deleted, err := s.users.IsDeleted(ctx, p.UserID); err != nil {
			return err
		} else if deleted {
			return errs.Newf(errs.Conflict, "账号已注销")
		}
		if _, ok, err := s.repo.Reseller(ctx, p.UserID, false); err != nil {
			return err
		} else if ok {
			return errAlreadyIn
		}
		// 先查再插；并发的两次提交由部分唯一索引 reseller_applications_one_pending 兜底
		if last, ok, err := s.repo.LatestApplication(ctx, p.UserID); err != nil {
			return err
		} else if ok && last.Status == AppPending {
			return errPendingExists
		}
		a := model.Application{
			UserID: p.UserID, Contact: in.Contact, Channel: in.Channel, ExpectedVolume: in.ExpectedVolume, Status: AppPending,
		}
		if err := s.repo.CreateApplication(ctx, &a); err != nil {
			if errors.Is(err, repo.ErrPendingExists) {
				return errPendingExists
			}
			return err
		}
		out = toApplicationView(a)
		// 联系方式是个人数据，审计只记有这件事
		return s.writeAudit(ctx, ActionApplied, resourceApplication, a.ID, map[string]any{"user_id": p.UserID.String()})
	})
	return out, err
}

// SetBrand 是分销商改自己的品牌名（App 里的配置名；空串 = 用套餐名）。暂停中也能改。
func (s *Service) SetBrand(ctx context.Context, brand string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	brand = strings.TrimSpace(brand)
	if utf8.RuneCountInString(brand) > brandMax || hasControl(brand) {
		return errs.Invalid(map[string]string{"brand_name": "品牌名最多 40 个字"})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errNotReseller
		}
		if m.BrandName == brand {
			return nil
		}
		if err := s.repo.UpdateReseller(ctx, p.UserID, map[string]any{"brand_name": brand}, s.clock()); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionBrandChanged, resourceUser, p.UserID, map[string]any{"before": m.BrandName, "after": brand})
	})
}

// SetTelegram 是分销商改自己的 TG 群链接（他卖出的订阅的导入页上「一键加入 TG 群」；空串 = 不显示）。
// 暂停中不能改（403）：暂停期间导入页本来就不显示，后台也可能刚清掉一条不合适的链接，不能让他再填回去。
func (s *Service) SetTelegram(ctx context.Context, raw string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	link, ok := tglink.Normalize(raw)
	if !ok {
		return errs.Invalid(map[string]string{"telegram_url": tglink.Message})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errNotReseller
		}
		if m.Status != StatusActive {
			return errSuspended
		}
		if m.TelegramURL == link {
			return nil
		}
		if err := s.repo.UpdateReseller(ctx, p.UserID, map[string]any{"telegram_url": link}, s.clock()); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionTelegramChanged, resourceUser, p.UserID, map[string]any{"before": m.TelegramURL, "after": link})
	})
}

// 简介、介绍的长度上限（与 00231 的 CHECK 一致）。
const (
	IntroMaxRunes = 30
	AboutMaxRunes = 500
)

// SetIntro 改自己的简介与介绍（导入页上显示）：去掉首尾空白，超长 422；只给 active 的分销商。
func (s *Service) SetIntro(ctx context.Context, intro, about string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	intro, about = strings.TrimSpace(intro), strings.TrimSpace(about)
	fields := map[string]string{}
	if utf8.RuneCountInString(intro) > IntroMaxRunes || strings.ContainsAny(intro, "\r\n\x00") {
		fields["intro"] = "简介一行、最多 " + strconv.Itoa(IntroMaxRunes) + " 个字"
	}
	if utf8.RuneCountInString(about) > AboutMaxRunes || strings.ContainsRune(about, 0) {
		fields["about"] = "介绍最多 " + strconv.Itoa(AboutMaxRunes) + " 个字"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errNotReseller
		}
		if m.Status != StatusActive {
			return errSuspended
		}
		if m.Intro == intro && m.About == about {
			return nil
		}
		if err := s.repo.UpdateReseller(ctx, p.UserID, map[string]any{"intro": intro, "about": about}, s.clock()); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionIntroChanged, resourceUser, p.UserID, map[string]any{"intro_changed": m.Intro != intro, "about_changed": m.About != about})
	})
}

// customLines 规整、校验自定义线路（分销商自己改与后台改同一口径）：每条去掉首尾空白，空行丢掉；
// 最多 3 条、每条 30 字、不许控制字符、不许重复。field 是出错时的字段名。
func customLines(raw []string, field string) ([]string, error) {
	lines := make([]string, 0, len(raw))
	for _, l := range raw {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > customLinesMax {
		return nil, errs.Invalid(map[string]string{field: "最多 3 条"})
	}
	seen := make(map[string]bool, len(lines))
	for _, l := range lines {
		if utf8.RuneCountInString(l) > customLineMaxLen || hasControl(l) {
			return nil, errs.Invalid(map[string]string{field: "每条最多 30 个字"})
		}
		if seen[l] {
			return nil, errs.Invalid(map[string]string{field: "有两条一样"})
		}
		seen[l] = true
	}
	return lines, nil
}

// SetCustomLines 是分销商改自己的自定义线路：他卖出的订阅在客户端里多出这几个同名的占位节点（只显示名字、连不上），
// 用来放官网、群组之类；空 = 不加。暂停中不能改（403），与 TG 群链接同理：暂停期间本来就不显示。
func (s *Service) SetCustomLines(ctx context.Context, raw []string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	lines, err := customLines(raw, "lines")
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, ok, err := s.repo.Reseller(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if !ok {
			return errNotReseller
		}
		if m.Status != StatusActive {
			return errSuspended
		}
		if slices.Equal(m.CustomLines, lines) {
			return nil
		}
		if err := s.repo.SetCustomLines(ctx, p.UserID, lines, s.clock()); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionCustomLinesChanged, resourceUser, p.UserID, map[string]any{"before": m.CustomLines, "after": lines})
	})
}

// hasControl 报告 s 里有没有控制字符（allow 里的除外）。
func hasControl(s string, allow ...rune) bool {
	for _, r := range s {
		if !unicode.IsControl(r) {
			continue
		}
		ok := false
		for _, a := range allow {
			if r == a {
				ok = true
			}
		}
		if !ok {
			return true
		}
	}
	return false
}
