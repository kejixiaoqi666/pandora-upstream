package service

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 拦截报告（2026-11-13，用户「按方案做」，参考别家订阅网关的「管理员 IP 黑名单拦截」通知）：
// 名单（令牌 / IP / 自动封禁 / UA 黑名单）在拦截模式下拦下一次带令牌的订阅拉取，而这个令牌背后真有一份能用的订阅时，
// 给告警中心和管理员群组发一份报告：结论与建议、风险分、账号（邮箱打码、套餐、剩余流量、到期）、来源（IP、归属地、网络类型）、
// 客户端、近 7 天拉取情况，告警里带到这个账号溯源画像的链接。只报告，不自动封号、不改拦截判断。
// 开关 guard_settings.block_report，缺省关。同一令牌 + 同一来源网络 6 小时只报一次。
//
// 热路径只做非阻塞入队；查订阅、查拉取日志、去重都在后台循环里做（每 10 秒一趟，一趟最多查 blockReportBatch 个）。
// 被拦的扫描器拿随机令牌刷时，队列满了就丢、一趟只查有限几个，不会把库打满；查不到有效订阅的直接丢掉，不占去重键。

const (
	blockReportDedup = 6 * time.Hour
	blockReportQueue = 128
	blockReportBatch = 10
	// 近 7 天拉取最多看这么多行（够数出次数、换了几个 IP、最近一次成功）
	blockReportRows = 2000
	blockReportDays = 7
)

// blockReportReasons 是会出报告的命中原因：都是「名单」类的明确拦截；机房、评分、限流这类本来就不针对某个用户，不报。
var blockReportReasons = map[string]bool{ReasonTokenDeny: true, ReasonIPDeny: true, ReasonAutoBan: true, ReasonUADeny: true}

// BlockedSub 是被拦令牌背后那份订阅的事实；subscription 的 BlockedTokenOwner 经 app 的适配器满足。
type BlockedSub struct {
	UserID         uuid.UUID
	PlanName       string
	Expired        bool
	PeriodEnd      time.Time
	Permanent      bool
	Unlimited      bool
	RemainingBytes int64
}

// BlockedSubs 按令牌哈希（TokenHash 的十六进制）找回能用的那份订阅；令牌不存在或失效回 false。
// TokenOwners 按令牌哈希批量认主人（含已吊销的凭据），给拦截记录标「是谁」；认不出的不在结果里。
// TokenHashesByUsers 反过来取这些用户名下全部凭据的令牌哈希（访问日志按账号筛被拦记录用）。
type BlockedSubs interface {
	BlockedTokenOwner(ctx context.Context, hashHex string) (BlockedSub, bool, error)
	TokenOwners(ctx context.Context, hashHexes []string) (map[string]uuid.UUID, error)
	TokenHashesByUsers(ctx context.Context, userIDs []uuid.UUID) ([]string, error)
}

// UseBlockedSubs 接上拦截报告与拦截记录认主人用的端口。可选：没接时不出报告（开关打开也一样）、拦截记录不标账号，所以不进 MissingPorts。
func (s *Service) UseBlockedSubs(b BlockedSubs) { s.blockedSubs = b }

type blockHit struct {
	hash, ip, ua, reason string
	at                   time.Time
}

// noteBlockHit 在 Check 里、确定要拦之后调：只订阅、带令牌、名单类原因、开关打开时非阻塞入队。
func (s *Service) noteBlockHit(snap *snapshot, scope, decision, reason, ip, ua, hash string) {
	if !snap.blockReport || scope != ScopeSubscription || decision != DecisionBlock || hash == "" || !blockReportReasons[reason] {
		return
	}
	if len(ua) > maxUALen {
		ua = ua[:maxUALen]
	}
	select {
	case s.blockHits <- blockHit{hash: hash, ip: ip, ua: ua, reason: reason, at: s.clock()}:
	default:
	}
}

// processBlockReports 由后台循环调：取出入队的命中，最多查 blockReportBatch 个，其余这趟丢掉。
func (s *Service) processBlockReports(ctx context.Context) {
	if s.alerter == nil || s.blockedSubs == nil {
		return
	}
	seen := map[string]bool{}
	checked := 0
	for {
		var h blockHit
		select {
		case h = <-s.blockHits:
		default:
			return
		}
		k := h.reason + "|" + h.hash + "|" + sourceNet(h.ip)
		if seen[k] || checked >= blockReportBatch {
			continue
		}
		seen[k] = true
		checked++
		if err := s.reportBlock(ctx, h); err != nil {
			plog.From(ctx).Warn("拦截报告发送失败", zap.String("reason", h.reason), zap.Error(err))
		}
	}
}

// reportBlock 查一次命中背后的订阅，能用就去重后发报告。
// 去重键只在确认令牌有效之后才写（随机令牌不占键）；已报过的先用 EXISTS 挡掉，不再查库。
func (s *Service) reportBlock(ctx context.Context, h blockHit) error {
	key := "guard:brep:" + h.hash[:16] + ":" + sourceNet(h.ip)
	if s.redis != nil {
		if n, err := s.redis.Exists(ctx, key).Result(); err != nil || n > 0 {
			return err
		}
	}
	sub, ok, err := s.blockedSubs.BlockedTokenOwner(ctx, h.hash)
	if err != nil || !ok {
		return err
	}
	if s.redis != nil {
		first, err := s.redis.SetNX(ctx, key, 1, blockReportDedup).Result()
		if err != nil || !first {
			return err
		}
	}
	in := blockReportInput{hit: h, sub: sub}
	if s.dir != nil {
		if m, err := s.dir.Emails(ctx, []uuid.UUID{sub.UserID}); err == nil {
			in.email = m[sub.UserID]
		}
	}
	if addr, err := netip.ParseAddr(h.ip); err == nil {
		addr = addr.Unmap()
		if s.class != nil {
			in.class = s.class.ClassifySource(ctx, addr)
		}
		if s.geo != nil {
			in.geo = s.geo.Lookup(addr).Display
		}
	}
	if s.redis != nil {
		if n, err := s.redis.PFCount(ctx, "guard:tip:"+h.hash[:16]).Result(); err == nil {
			in.distinctIPs = int(n)
		}
	}
	if s.behavior != nil {
		rows, err := s.behavior.FetchByUser(ctx, sub.UserID, h.at.Add(-blockReportDays*24*time.Hour), blockReportRows)
		if err == nil {
			in.radar = radarOf(rows, h.ip)
			in.radarOK = true
		}
	}
	a := blockReportAlert(in)
	if _, err := s.alerter.NotifyAdminsDefense(ctx, a); err != nil {
		return err
	}
	return nil
}

type blockReportInput struct {
	hit         blockHit
	sub         BlockedSub
	email       string
	class       ipintel.Class
	geo         string
	distinctIPs int
	radar       radar
	radarOK     bool
}

// radar 是这个账号近 7 天的拉取情况。
type radar struct {
	pulls, failures int
	ips             int
	// otherOK 是从别的来源 IP 成功拉过的次数（判断「是不是拦到了正在正常用的人」）
	otherOK int
	lastOK  time.Time
}

func radarOf(rows []FetchRow, blockedIP string) radar {
	var r radar
	ips := map[string]bool{}
	blocked := sourceNet(blockedIP)
	for _, row := range rows {
		ips[sourceNet(row.IP)] = true
		if row.Result != "ok" {
			r.failures++
			continue
		}
		r.pulls++
		if row.At.After(r.lastOK) {
			r.lastOK = row.At
		}
		if sourceNet(row.IP) != blocked {
			r.otherOK++
		}
	}
	r.ips = len(ips)
	return r
}

// blockReportAlert 把事实写成一条告警（纯函数）。告警中心与 Telegram 都按 notify 的字数截断：标题 60、来源 80、正文与建议各 300。
func blockReportAlert(in blockReportInput) Alert {
	total, _ := score(scoreInput{ua: in.hit.ua, class: in.class, distinctIPs: in.distinctIPs})
	verdict, advice := blockVerdict(in, total)

	var b strings.Builder
	fmt.Fprintf(&b, "结论：%s。账号 %s，套餐 %s（%s，%s），令牌指纹 %s。", verdict, maskEmail(in.email), orDash(in.sub.PlanName),
		remainingText(in.sub), expiryText(in.sub), in.hit.hash[:12])
	fmt.Fprintf(&b, "来源 %s（%s）。客户端 %s。风险 %d 分。", in.hit.ip, sourceText(in.class, in.geo), orDash(clipUA(in.hit.ua)), total)
	if in.radarOK {
		fmt.Fprintf(&b, "近 7 天：成功拉取 %d 次、失败 %d 次、%d 个来源", in.radar.pulls, in.radar.failures, in.radar.ips)
		if !in.radar.lastOK.IsZero() {
			b.WriteString("，最近成功 " + in.radar.lastOK.In(beijing).Format("01-02 15:04"))
		}
		b.WriteString("。")
	}
	return Alert{
		Key:      "guard-block:" + in.hit.hash[:16] + ":" + sourceNet(in.hit.ip),
		Title:    "名单拦下了有效订阅",
		Server:   blockReasonText(in.hit.reason),
		Detail:   b.String(),
		Advice:   advice,
		Severity: AlertWarn,
		Trace:    "account=" + in.sub.UserID.String(),
	}
}

// blockVerdict 给结论与建议。只是提示，处置交人。
func blockVerdict(in blockReportInput, total int) (verdict, advice string) {
	shared := in.class.Kind == ipintel.KindISP || in.class.Kind == ipintel.KindMobile || in.class.Kind == ipintel.KindEducation
	switch {
	case in.radarOK && in.radar.otherOK > 0 && shared:
		return "疑似误拦正常用户", "这个账号最近从别的地方正常在用，被拦的是家宽或手机网络。核对溯源后，确认是误拦就到「安全 › 名单」删掉对应条目。"
	case in.class.Kind == ipintel.KindDatacenter || in.class.Kind == ipintel.KindScanner || in.distinctIPs >= 10:
		return "疑似订阅外泄或被转卖", "被拦的是机房或扫描来源，或这份订阅来源很多。看溯源确认后给用户换链接；拦截保持不动。"
	case total >= 60:
		return "高风险来源，已拦下", "看溯源确认来源与账号的关系；必要时给用户换链接。"
	}
	return "已拦下", "看溯源确认是不是用户本人；是本人就到「安全 › 名单」放行，不是就保持拦截。"
}

// maskEmail 只留本地部分前两位与域名：ab***@example.com。
func maskEmail(e string) string {
	at := strings.LastIndexByte(e, '@')
	if at <= 0 {
		return "（取不到邮箱）"
	}
	local := []rune(e[:at])
	keep := 2
	if len(local) < keep {
		keep = len(local)
	}
	return string(local[:keep]) + "***" + e[at:]
}

func remainingText(sub BlockedSub) string {
	if sub.Unlimited {
		return "流量不限"
	}
	return "剩 " + strconv.FormatFloat(float64(sub.RemainingBytes)/(1<<30), 'f', 1, 64) + " GB"
}

func expiryText(sub BlockedSub) string {
	switch {
	case sub.Permanent:
		return "长期有效"
	case sub.Expired:
		return "已到期 " + sub.PeriodEnd.In(beijing).Format("2006-01-02")
	}
	return "到期 " + sub.PeriodEnd.In(beijing).Format("2006-01-02")
}

// sourceText 是「归属地 · 网络类型 · 运营商名」，缺的项不写。
func sourceText(c ipintel.Class, geo string) string {
	var parts []string
	if geo != "" {
		parts = append(parts, geo)
	}
	parts = append(parts, kindText(c.Kind))
	if c.ASName != "" {
		name := c.ASName
		if r := []rune(name); len(r) > 24 {
			name = string(r[:24])
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, " · ")
}

func kindText(k ipintel.Kind) string {
	switch k {
	case ipintel.KindISP:
		return "家宽"
	case ipintel.KindMobile:
		return "手机网络"
	case ipintel.KindDatacenter:
		return "机房"
	case ipintel.KindScanner:
		return "扫描器"
	case ipintel.KindTor:
		return "Tor 出口"
	case ipintel.KindEducation:
		return "教育网"
	case ipintel.KindPrivate:
		return "内网"
	}
	return "网络类型未知"
}

func blockReasonText(r string) string {
	switch r {
	case ReasonTokenDeny:
		return "令牌黑名单"
	case ReasonIPDeny:
		return "IP 黑名单"
	case ReasonAutoBan:
		return "自动封禁"
	case ReasonUADeny:
		return "客户端黑名单"
	}
	return r
}

func clipUA(ua string) string {
	if r := []rune(ua); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return ua
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
