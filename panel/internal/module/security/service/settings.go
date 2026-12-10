package service

import (
	"context"
	"strings"
	"time"

	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// Settings 是防御设置。
type Settings struct {
	Mode            string
	SubIPPerMinute  int
	BlockDatacenter bool
	BlockScanner    bool
	// 风险评分的三档线；0 = 这一档不启用
	ScoreObserve, ScoreHoneypot, ScoreBlock int
	// 网站入口（登录、注册等）
	SiteIPPerMinute     int
	SiteBlockDatacenter bool
	SiteBlockScanner    bool
	// SiteChallenge：网站入口命中后不直接拦，先要求人机验证（需要人机验证已配好；没配好退回直接拦）
	SiteChallenge bool
	// SiteRequireIPv4：用户登录与登录后使用面板必须走 IPv4，IPv6 来源被拒（只管用户端，不管后台、订阅拉取和节点通道）
	SiteRequireIPv4 bool
	// SubEnumLimit：同一来源 10 分钟内试了多少个不存在的订阅令牌就判命中（猜链接）；0 = 不启用
	SubEnumLimit int
	// SubWatermark：订阅正文里嵌入每份凭据固定的标记（Clash 系、Surge 系、sing-box），订阅被转贴时可以查回是哪个账号
	SubWatermark bool
	// InsiderGroupSNI：内鬼组改拿真线路，每台 Reality 节点最后一个 server_name 只发给组内账号（subscription render.WithGroupSNI）；关着照旧假线路
	InsiderGroupSNI bool
	// 告警阈值：每小时命中数、同一令牌 24 小时内不同来源 IP 数；0 = 不告警
	AlertHitsPerHour, AlertLeakIPs int
	// SubDailyPullLimit：同一订阅令牌一天最多拉几次；0 = 不限（autoban.go）
	SubDailyPullLimit int
	// AutoBan：自动临时封禁；AutoBanHits 是 10 分钟内坏请求次数门槛，AutoBanMinutes 是封多久
	AutoBan                     bool
	AutoBanHits, AutoBanMinutes int
	// BlockReport：名单拦下带有效令牌的拉取时出拦截报告（block_report.go）
	BlockReport bool
	// CouseDisconnect：家庭合用并发清洁出口 IP 超设备上限时短时断连（默认关闭 false）；CouseDisconnectMinutes 是断连时长（1-60 分钟，默认 5）
	CouseDisconnect        bool
	CouseDisconnectMinutes int
	UpdatedAt              time.Time
}

// GetSettings 读设置。
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	st, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return settingsFrom(st), nil
}

// SaveSettings 写设置并立即刷新快照；reason 选填（写进审计的 reason）。
func (s *Service) SaveSettings(ctx context.Context, in Settings, reason string) (Settings, error) {
	in = withBanDefaults(in)
	fields := validateSettings(in)
	reason, rerr := requireReason(reason)
	if rerr != nil {
		fields["reason"] = rerr.Fields["reason"]
	}
	if len(fields) > 0 {
		return Settings{}, errs.Invalid(fields)
	}
	before, err := s.repo.GetSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return s.saveValidated(ctx, in, before, reason)
}

// ResetToMonitor 把防御回到监控模式（只记录、不拦），其余设置不动；给「拦错了人、连后台都进不去」时在服务器本机用
// （pandora admin guard-reset）。已经是监控模式时什么都不做。
func (s *Service) ResetToMonitor(ctx context.Context, reason string) (changed bool, err error) {
	before, err := s.repo.GetSettings(ctx)
	if err != nil {
		return false, err
	}
	if before.Mode == ModeMonitor {
		return false, nil
	}
	in := settingsFrom(before)
	in.Mode = ModeMonitor
	if _, err := s.saveValidated(ctx, in, before, reason); err != nil {
		return false, err
	}
	return true, nil
}

// reasonMax 是修改原因的最大字数，与节点防御的写操作同口径。
const reasonMax = 200

// requireReason 规整并校验「修改原因」：去首尾空白、≤200 个字；选填，空串原样放行（11-10 后台重做第三批起原因改选填）。
func requireReason(raw string) (string, *errs.Error) {
	r := strings.TrimSpace(raw)
	if len([]rune(r)) > reasonMax {
		return "", errs.Invalid(map[string]string{"reason": "修改原因最多 200 个字"})
	}
	return r, nil
}

// 自动封禁与合用断连的缺省值（与迁移 00127 / 00224 的列缺省一致）。
const (
	defaultAutoBanHits            = 30
	defaultAutoBanMinutes         = 60
	defaultCouseDisconnectMinutes = 5
)

// withBanDefaults 给没填（0）的自动封禁门槛、时长与家庭合用断连时长补缺省值：老调用方不带这些键时保存不该因此 422。
func withBanDefaults(in Settings) Settings {
	if in.AutoBanHits == 0 {
		in.AutoBanHits = defaultAutoBanHits
	}
	if in.AutoBanMinutes == 0 {
		in.AutoBanMinutes = defaultAutoBanMinutes
	}
	if in.CouseDisconnectMinutes == 0 {
		in.CouseDisconnectMinutes = defaultCouseDisconnectMinutes
	}
	return in
}

// validateSettings 校验一份设置，返回字段名到提示；空 = 合法。保存和配置模拟共用。
func validateSettings(in Settings) map[string]string {
	fields := map[string]string{}
	if in.Mode != ModeMonitor && in.Mode != ModeEnforce {
		fields["mode"] = "只能是监控或拦截"
	}
	if in.SubIPPerMinute < 0 || in.SubIPPerMinute > 100000 {
		fields["sub_ip_per_minute"] = "填 0 到 100000，0 表示不额外限制"
	}
	if in.SiteIPPerMinute < 0 || in.SiteIPPerMinute > 100000 {
		fields["site_ip_per_minute"] = "填 0 到 100000，0 表示不额外限制"
	}
	if in.SubEnumLimit < 0 || in.SubEnumLimit > 200 {
		fields["sub_enum_limit"] = "填 0 到 200，0 表示不启用"
	}
	if in.AlertHitsPerHour < 0 || in.AlertHitsPerHour > 10_000_000 {
		fields["alert_hits_per_hour"] = "填 0 到 10000000，0 表示不告警"
	}
	if in.AlertLeakIPs < 0 || in.AlertLeakIPs > 1000 {
		fields["alert_leak_ips"] = "填 0 到 1000，0 表示不告警"
	}
	if in.SubDailyPullLimit < 0 || in.SubDailyPullLimit > 100000 {
		fields["sub_daily_pull_limit"] = "填 0 到 100000，0 表示不限"
	}
	if in.AutoBanHits < 5 || in.AutoBanHits > 10000 {
		fields["auto_ban_hits"] = "填 5 到 10000"
	}
	if in.AutoBanMinutes < 5 || in.AutoBanMinutes > 43200 {
		fields["auto_ban_minutes"] = "填 5 到 43200 分钟（30 天）"
	}
	if in.CouseDisconnectMinutes < 1 || in.CouseDisconnectMinutes > 60 {
		fields["couse_disconnect_minutes"] = "填 1 到 60 分钟"
	}
	for name, v := range map[string]int{"score_observe": in.ScoreObserve, "score_honeypot": in.ScoreHoneypot, "score_block": in.ScoreBlock} {
		if v < 0 || v > 1000 {
			fields[name] = "填 0 到 1000，0 表示不启用这一档"
		}
	}
	if len(fields) == 0 {
		if msg := scoreOrderProblem(in.ScoreObserve, in.ScoreHoneypot, in.ScoreBlock); msg != "" {
			fields["score_honeypot"] = msg
		}
	}
	return fields
}

func (s *Service) saveValidated(ctx context.Context, in Settings, before model.Settings, reason string) (Settings, error) {
	next := model.Settings{
		Mode: in.Mode, SubIPPerMinute: in.SubIPPerMinute, BlockDatacenter: in.BlockDatacenter, BlockScanner: in.BlockScanner,
		ScoreObserve: in.ScoreObserve, ScoreHoneypot: in.ScoreHoneypot, ScoreBlock: in.ScoreBlock,
		SiteIPPerMinute: in.SiteIPPerMinute, SiteBlockDatacenter: in.SiteBlockDatacenter, SiteBlockScanner: in.SiteBlockScanner, SiteChallenge: in.SiteChallenge, SiteRequireIPv4: in.SiteRequireIPv4, SubEnumLimit: in.SubEnumLimit, SubWatermark: in.SubWatermark, InsiderGroupSNI: in.InsiderGroupSNI,
		AlertHitsPerHour: in.AlertHitsPerHour, AlertLeakIPs: in.AlertLeakIPs,
		SubDailyPullLimit: in.SubDailyPullLimit, AutoBan: in.AutoBan, AutoBanHits: in.AutoBanHits, AutoBanMinutes: in.AutoBanMinutes, BlockReport: in.BlockReport,
		CouseDisconnect: in.CouseDisconnect, CouseDisconnectMinutes: in.CouseDisconnectMinutes,
	}
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		next.UpdatedBy = &id
	}
	// 设置与审计同一个事务：审计写不进去，设置也不落库（不留下没有记录的改动）；快照等提交后再换
	if err := s.inTx(ctx, func(ctx context.Context) error {
		if err := s.repo.SaveSettings(ctx, next); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionSettingsSave, ResourceType: "guard_settings", Data: map[string]any{
			"before": settingsAudit(before),
			"after":  settingsAudit(next),
			"reason": reason,
		}})
	}); err != nil {
		return Settings{}, err
	}
	if err := s.Reload(ctx); err != nil {
		return Settings{}, err
	}
	if before.CouseDisconnect && !next.CouseDisconnect {
		if _, err := s.EnforceCoUseDisconnects(ctx); err != nil {
			plog.From(ctx).Warn("关闭合用短时断连后立即恢复现存租约失败，将由周期任务重试", zap.Error(err))
		}
	}
	return s.GetSettings(ctx)
}

func settingsFrom(st model.Settings) Settings {
	mins := st.CouseDisconnectMinutes
	if mins <= 0 {
		mins = defaultCouseDisconnectMinutes
	}
	return Settings{
		Mode: st.Mode, SubIPPerMinute: st.SubIPPerMinute, BlockDatacenter: st.BlockDatacenter, BlockScanner: st.BlockScanner,
		ScoreObserve: st.ScoreObserve, ScoreHoneypot: st.ScoreHoneypot, ScoreBlock: st.ScoreBlock,
		SiteIPPerMinute: st.SiteIPPerMinute, SiteBlockDatacenter: st.SiteBlockDatacenter, SiteBlockScanner: st.SiteBlockScanner, SiteChallenge: st.SiteChallenge, SiteRequireIPv4: st.SiteRequireIPv4, SubEnumLimit: st.SubEnumLimit, SubWatermark: st.SubWatermark, InsiderGroupSNI: st.InsiderGroupSNI,
		AlertHitsPerHour: st.AlertHitsPerHour, AlertLeakIPs: st.AlertLeakIPs,
		SubDailyPullLimit: st.SubDailyPullLimit, AutoBan: st.AutoBan, AutoBanHits: st.AutoBanHits, AutoBanMinutes: st.AutoBanMinutes, BlockReport: st.BlockReport,
		CouseDisconnect: st.CouseDisconnect, CouseDisconnectMinutes: mins,
		UpdatedAt: st.UpdatedAt,
	}
}

func settingsAudit(st model.Settings) map[string]any {
	return map[string]any{
		"mode": st.Mode, "sub_ip_per_minute": st.SubIPPerMinute, "block_datacenter": st.BlockDatacenter, "block_scanner": st.BlockScanner,
		"score_observe": st.ScoreObserve, "score_honeypot": st.ScoreHoneypot, "score_block": st.ScoreBlock,
		"site_ip_per_minute": st.SiteIPPerMinute, "site_block_datacenter": st.SiteBlockDatacenter, "site_block_scanner": st.SiteBlockScanner, "site_challenge": st.SiteChallenge, "site_require_ipv4": st.SiteRequireIPv4, "sub_enum_limit": st.SubEnumLimit, "sub_watermark": st.SubWatermark, "insider_group_sni": st.InsiderGroupSNI,
		"alert_hits_per_hour": st.AlertHitsPerHour, "alert_leak_ips": st.AlertLeakIPs,
		"sub_daily_pull_limit": st.SubDailyPullLimit, "auto_ban": st.AutoBan, "auto_ban_hits": st.AutoBanHits, "auto_ban_minutes": st.AutoBanMinutes, "block_report": st.BlockReport,
		"couse_disconnect": st.CouseDisconnect, "couse_disconnect_minutes": st.CouseDisconnectMinutes,
	}
}

// scoreOrderProblem 要求启用的几档线从低到高：观察 <= 蜜罐 <= 拦截，否则低的那档永远轮不到。
func scoreOrderProblem(observe, honeypot, block int) string {
	if observe > 0 && honeypot > 0 && observe > honeypot {
		return "观察线不能高于蜜罐线"
	}
	if honeypot > 0 && block > 0 && honeypot > block {
		return "蜜罐线不能高于拦截线"
	}
	if observe > 0 && block > 0 && observe > block {
		return "观察线不能高于拦截线"
	}
	return ""
}
