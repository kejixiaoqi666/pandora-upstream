package service

// 订阅拉取：全站唯一一个不登录、来自公网、任何人都能访问的业务接口。
//
// 认证不通过的请求（前缀或令牌不对、凭据失效、订阅已停用、主人账号停用）一律回 ErrPullDenied，handler 回伪装 404，
// 与「这个路径不存在」无法区分。唯一的例外是「令牌有效、订阅过期、续费窗口没关」：回一条到期提示节点
// （持有有效令牌的人本来就知道链接是真的，告诉他过期了不泄露新信息）。
//
// 认证从不缓存：换链接或吊销后，旧链接下一次拉取就失效。前缀生成后不变，读到一次就留在进程里。

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

const (
	// minTokenLen 以下的令牌连库都不查：扫描器的绝大多数试探止于此。
	minTokenLen = 16
	// 客户端回来拉取的间隔（小时）：正常 12；过期 1，续费后很快拉回真实线路。
	updateIntervalHours        = 12
	expiredUpdateIntervalHours = 1
	// ownerActive 是订阅主人账号的正常状态（identity 的 users.status）；其余（停用、封禁）拉不到任何东西。
	ownerActive = "active"
)

// tokenExts 是客户端常给链接加的扩展名（让自己认得出格式），比对前去掉。
var tokenExts = []string{".yaml", ".yml", ".json", ".txt", ".conf"}

// TrimTokenExt 去掉令牌上客户端加的扩展名（tokenExts）。认证与交给防御中心的令牌都要先过它：
// 防御中心按令牌算哈希（黑名单、每令牌日额度、多 IP 泄露检测），两边不一致时加个 .yaml 就能绕过。
func TrimTokenExt(token string) string {
	for _, ext := range tokenExts {
		token = strings.TrimSuffix(token, ext)
	}
	return token
}

// pullVerdict 是一次拉取的认证结论。
type pullVerdict int

const (
	pullDenied pullVerdict = iota
	pullLive
	pullExpired
	// pullGrantOnly：订阅本身已过期或停用（含续费窗口已关），凭据还可用（有效或在宽限内），且名单的 grant_only 一支放行它
	// （grantOnlyServing → repo.GrantOnlyServing，与名单同一个条件：绑着有效独立节点授权、冻住的流量没用完、不是分销订阅）：照常下发，只给授权的节点。
	// 名单里没有它（授权到期、收回或流量用完）就拒；关窗时绑着有效授权的不吊销凭据（expire.go，待拍板第 97 项）
	pullGrantOnly
	// pullPaused：订阅生效（或过期后只剩独立节点授权，即本该是 pullGrantOnly），但处于不活跃暂停（迁移 00222，system / reseller / admin 任一来源）：回一条暂停提示节点，
	// 不给真实线路；私有 DoH 按非生效拒绝（covers.go）。到期照走，名单不动，已导入的节点照常能连。
	pullPaused
)

// credRevoked 是凭据状态「已吊销」（subscription_credentials.status）。
const credRevoked = "revoked"

// verdictOf 判定按哈希取回的凭据与订阅能不能拉：
//   - 凭据 active，或已吊销但还在宽限期内（grace_until 晚于 now），才算有效；否则 denied；
//   - 凭据有效时按订阅的状态口径：生效 → live；可救回（过期、续费窗口没关）→ expired；已停用 → denied。
func verdictOf(credStatus string, graceUntil *time.Time, st State, now time.Time) pullVerdict {
	usable := credStatus == "active" || (graceUntil != nil && graceUntil.After(now))
	if !usable {
		return pullDenied
	}
	switch st {
	case StateLive:
		return pullLive
	case StateRevivable:
		return pullExpired
	}
	return pullDenied
}

// Pull 完成一次订阅拉取：认证、渲染、限流、记日志。
//
// 返回的错误：ErrPullDenied（handler 回伪装 404）；errs.RateLimited（带 RetryAfterSeconds，回 429）；
// ErrDeliveryUnavailable（分发依赖或线路来源没装配，回 503）；其余是读库、取线路之类的内部错误（handler 记 ERROR、回伪装 404）。
func (s *Service) Pull(ctx context.Context, req PullRequest) (PullResult, error) {
	d, err := s.needDelivery()
	if err != nil {
		return PullResult{}, err
	}
	ua := reqmeta.From(ctx).UserAgent
	family := render.UAFamily(ua)
	format := render.DetectFormat(ua, req.Target)
	auth, err := s.authenticate(ctx, d, req.Prefix, req.Token, family, "")
	if err != nil {
		return PullResult{}, err
	}
	row, owner, verdict, token := auth.row, auth.owner, auth.verdict, auth.token
	if (verdict == pullLive || verdict == pullGrantOnly) && s.nodes == nil {
		return PullResult{}, ErrDeliveryUnavailable
	}
	if verdict == pullLive && row.ActivationPending && countsAsFirstUse(ua, family) {
		// 分销订阅被客户第一次拉取：从这一刻开始计时（周期与配额窗口整体平移），再按新的期末回给客户端
		act, err := s.activateOnFirstUse(ctx, row.SubscriptionID)
		if err != nil {
			return PullResult{}, err
		}
		row.PeriodEnd, row.ActivationPending = act.PeriodEnd, false
		if row.TrafficPeriodEnd != nil {
			shifted := row.TrafficPeriodEnd.Add(act.Shift)
			row.TrafficPeriodEnd = &shifted
		}
	}
	now := s.clock()

	credID, subID := row.CredentialID, row.SubscriptionID
	entry := fetchEntry{credID: &credID, subID: &subID, format: format, family: family}
	// fail 在认证通过之后出错时记一条 error 日志，再把错误交回（handler 记 ERROR、回伪装 404）
	fail := func(err error) (PullResult, error) {
		s.logFetch(ctx, d, entry.with(FetchError, 0, 0))
		return PullResult{}, err
	}
	cfg, err := d.Settings.SubscriptionDelivery(ctx)
	if err != nil {
		return fail(err)
	}
	// 订阅导入限时：窗口关着时第三方客户端拉不到（伪装 404，日志记 import_closed）。链接与节点身份都不动
	if importClosed(cfg.ImportGuard, row, req.PandoraTypes, verdict, reqmeta.From(ctx).Ops, now) {
		s.recordImportClosed(ctx, d, row, family, format)
		return PullResult{}, ErrImportClosed
	}
	site, err := s.settings.Site(ctx)
	if err != nil {
		return fail(err)
	}
	profile, customLines, err := s.profileOf(ctx, row, site.Name, now)
	if err != nil {
		return fail(err)
	}
	if format == render.FormatShadowrocketConfig {
		profile = strings.TrimSuffix(profile, ".conf") + ".conf"
	}
	res := PullResult{
		Userinfo:           userinfoOf(row),
		ContentDisposition: render.ContentDisposition(profile),
	}

	if verdict == pullExpired || verdict == pullPaused {
		notice, result := render.ExpiredNotice(row.PeriodEnd, siteLocation(site.Timezone)), FetchExpired
		if verdict == pullPaused {
			notice, result = pausedNotice(*row.PausedBy, row.Reseller), FetchPaused
		}
		res.Body, res.ContentType = render.RenderExpired(format, notice)
		res.ETag = etagOf(res.Body)
		if etagMatches(req.IfNoneMatch, res.ETag) {
			res.NotModified = true
			res.Body = nil
		}
		res.UpdateIntervalHours = expiredUpdateIntervalHours
		res.Expired = true
		if !row.Reseller && verdict == pullExpired {
			// 分销订阅不给续费页：那是我们的用户端，客户找分销商续
			res.WebPageURL = renewalPageURL(d.siteBase(ctx), subID)
		}
		if err := s.allowFetch(ctx, d, cfg.FetchLimitPerHour, entry, result); err != nil {
			return PullResult{}, err
		}
		if err := s.recordFetch(ctx, d, entry.with(result, 0, len(res.Body))); err != nil {
			return PullResult{}, err
		}
		return res, nil
	}

	nodes, err := s.deliverableNodes(ctx, row, owner, verdict == pullGrantOnly)
	if err != nil {
		return fail(err)
	}
	if s.fakeLines(row.UserID) {
		row.ProxyUUID = fakeProxyUUID(row.UserID)
	} else {
		nodes = s.applyLineMarks(d, nodes, credID)
	}
	// 订阅附加设置与订阅域名分组走进程内快照（30 秒过期），不每次拉取都查库
	ex, err := s.extras.get(ctx, d.Extras, extrasSource{s}, now)
	if err != nil {
		return fail(err)
	}
	covers, err := s.covers.get(ctx, s.nodes, now)
	if err != nil {
		return fail(err)
	}
	subscribeURL := subscribeURLFor(ex, row.Reseller, owner.UserGroupID, d.siteBase(ctx), req.Prefix, token)
	// 按 UA 选客户端内核认得的写法。nodes 可能来自 node 模块的进程内缓存、被别的请求共享：只读不改（前处理只改副本）
	li := liveInput{
		Format: format, Nodes: nodes, Row: row, UA: ua, Options: d.Render, Extras: ex,
		Types: req.Types, Filter: req.Filter, PandoraTypes: req.PandoraTypes, Loc: siteLocation(site.Timezone),
		SubscribeURL: subscribeURL,
		Covers:       covers, DoHURL: dohURLFor(d.DoHBase, req.Prefix, token, subscribeURL, covers),
		DoHBackups:  dohBackupURLsFor(d.DoHBackupBases, req.Prefix, token, covers),
		DNSBackups:  dnsBackupsFor(d.DNSBackups, covers),
		CustomLines: customLines,
		Now:         now,
	}
	// ETag 只对配置决定因子取值（排除随流量/时间变化的 InfoLines），直接按输入算摘要而不再渲染第二遍。
	// 304 也照常渲染一次：拉取日志记的是实际写出的节点数（按格式、types/filter 与兼容性跳过之后），
	// 用 len(nodes) 代替会让同一份订阅的日志随是否命中缓存而变。
	renderReq := liveRequest(li)
	res.UpdateIntervalHours = updateIntervalHours
	res.ETag = etagOfSum(render.ConfigDigest(renderReq, li.CustomLines, s.watermarkMark(d, format, credID), d.BuildTag))
	body, contentType, count := render.RenderRequest(renderReq)
	if etagMatches(req.IfNoneMatch, res.ETag) {
		res.NotModified = true
		body = nil
	} else {
		body = s.applyWatermark(d, body, format, credID)
		res.Body, res.ContentType = body, contentType
	}
	// 读取与渲染都完成后才占限流额度：失败的请求不占
	if err := s.allowFetch(ctx, d, cfg.FetchLimitPerHour, entry, FetchOK); err != nil {
		return PullResult{}, err
	}
	if importGuarded(cfg.ImportGuard, row, req.PandoraTypes, verdict, reqmeta.From(ctx).Ops) && cfg.ImportGuard == settingssvc.ImportGuardFirst {
		// 「导入一次后失效」：成功下发这一次就关窗；并发的另一次拉取抢不到就按窗口已关处理
		ok, err := s.repo.ConsumeImport(ctx, credID, now)
		if err != nil {
			return fail(subErr(err))
		}
		if !ok {
			s.recordImportClosed(ctx, d, row, family, format)
			return PullResult{}, ErrImportClosed
		}
	}
	sent := len(body)
	if res.NotModified {
		sent = 0
	}
	if err := s.recordFetch(ctx, d, entry.with(FetchOK, count, sent)); err != nil {
		return PullResult{}, err
	}
	// 经令牌主人所在组的订阅域名到达的成功拉取，是这个域名「能连上」的信号；别组的域名（Host 可伪造）不加分。
	// 按拉取者 IP 的省份与运营商同时记三级；查归属地在凭据去重通过之后才做（同一凭据对同一域名每小时一次）。
	// 进程内攒批写 Redis，不多一次往返
	if base, ok := ex.domains.hostBaseURL(req.Host); ok && groupHas(ex.domains.groupForSub(row.Reseller, owner.UserGroupID), base) {
		s.scores.NoteSuccess(ctx, base, credID.String(), func() domainRegion { return s.regionOf(reqmeta.From(ctx).IP) }, now)
	}
	return res, nil
}

// importGuarded 判断这次拉取要不要过导入窗口（订阅导入限时）。不过的：开关关着；分销订阅（分销商自己管客户）；
// 自家客户端（带 X-Pandora-Core-Types 头，用长期链接自动更新）；过期提示（只回一条提示节点，不含线路）；运维拉取。
// 自家客户端靠请求头认，请求头可以伪造：这是防「链接被转手后导进别的客户端」，不防刻意仿冒。
// importClosed 报告这次请求是否因导入窗口关着被拒（拉取与导入页共用，导入页不消耗 first 模式的那一次）。
func importClosed(mode string, row repo.PullRow, pandoraTypes string, verdict pullVerdict, ops bool, now time.Time) bool {
	return importGuarded(mode, row, pandoraTypes, verdict, ops) && (row.ImportOpenUntil == nil || !row.ImportOpenUntil.After(now))
}

func importGuarded(mode string, row repo.PullRow, pandoraTypes string, verdict pullVerdict, ops bool) bool {
	if mode != settingssvc.ImportGuardFirst && mode != settingssvc.ImportGuardWindow {
		return false
	}
	if row.Reseller || ops || strings.TrimSpace(pandoraTypes) != "" {
		return false
	}
	return verdict == pullLive || verdict == pullGrantOnly
}

// profileOf 是 App 里显示的配置名与分销商的自定义线路。配置名：零售订阅「备注名」或「站点名 · 套餐名」（render.ProfileName）；
// 分销订阅是分销商品牌名，没设用套餐名，绝不带站点名（resellerProfileName）。自定义线路只有分销订阅有（一次读分销商取齐）。
func (s *Service) profileOf(ctx context.Context, row repo.PullRow, siteName string, now time.Time) (string, []string, error) {
	plan := s.planNames.get(ctx, s.catalog, row.PlanID, now)
	if row.Reseller {
		brand, err := s.brands.Brand(ctx, row.UserID)
		if err != nil {
			return "", nil, err
		}
		return resellerProfileName(brand.Name, plan), brand.CustomLines, nil
	}
	label := ""
	if row.Label != nil {
		label = *row.Label
	}
	return render.ProfileName(siteName, label, plan), nil, nil
}

// pullAuth 是一次认证通过的结果。
type pullAuth struct {
	row     repo.PullRow
	owner   identitysvc.User
	verdict pullVerdict
	// token 是去掉扩展名之后的令牌（拼订阅链接用）
	token string
	// gone 只在拒绝时有意义：令牌不存在，或凭据已吊销且过了宽限期——回不来的拒绝，私有 DoH 据此缓存（doh_denied.go）
	gone bool
}

// authenticate 是订阅拉取与私有 DoH 共用的认证：前缀、令牌、凭据、订阅状态、主人账号。
// 任何一步不过都回 ErrPullDenied，并已按来源采样记过日志；认证本身不缓存（私有 DoH 另把回不来的拒绝缓存几分钟，见 doh_denied.go）。
// 拒绝时返回的 pullAuth 只有 gone 有意义。via 写进失败日志的 format 列：拉取与导入页传空，私有 DoH 传 FetchViaDoH。
func (s *Service) authenticate(ctx context.Context, d *Delivery, prefix, rawToken, family string, via render.Format) (pullAuth, error) {
	token := TrimTokenExt(rawToken)
	ok, err := s.matchPrefix(ctx, d, prefix)
	if err != nil {
		return pullAuth{}, err
	}
	if !ok || len(token) < minTokenLen {
		s.recordUnauthenticated(ctx, d, family, via)
		return pullAuth{}, ErrPullDenied
	}
	sum := sha256.Sum256([]byte(token))
	now := s.clock()
	row, found, err := s.repo.PullByTokenHash(ctx, sum[:], now)
	if err != nil {
		return pullAuth{}, subErr(err)
	}
	verdict := pullDenied
	// 库里按唯一索引等值查到之后，再做一次定时安全比较
	if found && hmac.Equal(row.TokenHash, sum[:]) {
		st := StateAt(row.Status, row.PeriodEnd, row.RenewalClosedAt, row.ActivationPending, now)
		verdict = verdictOf(row.CredentialStatus, row.GraceUntil, st, now)
		if st != StateLive && (row.CredentialStatus == "active" || (row.GraceUntil != nil && row.GraceUntil.After(now))) {
			// 套餐过期了，但买过的独立节点还能用：名单里有它，链接就照常能拉，只下发这些节点（与名单同一个判断）
			serves, err := s.grantOnlyServing(ctx, row.UserID, []uuid.UUID{row.SubscriptionID}, now)
			if err != nil {
				return pullAuth{}, err
			}
			if serves[row.SubscriptionID] {
				verdict = pullGrantOnly
			}
		}
	}
	if verdict == pullDenied {
		if found && row.CredentialStatus == credRevoked {
			// 重置过的旧链接过了宽限期仍在被拉：归到凭据上，查是谁的旧链接、从哪来；对外与不存在的链接一样
			s.recordRevoked(ctx, d, row, family, via)
		} else {
			s.recordUnauthenticated(ctx, d, family, via)
		}
		inGrace := row.GraceUntil != nil && row.GraceUntil.After(now)
		return pullAuth{gone: !found || (row.CredentialStatus == credRevoked && !inGrace)}, ErrPullDenied
	}
	// 主人账号停用、封禁：按「不在服务」处理（与节点名单不收他的订阅同一口径），过期提示也不给；
	// 凭据不吊销，恢复后原链接照常可用。线路要的用户组也取自这一次读取，不再另读
	owner, err := d.Owners.Get(ctx, row.UserID)
	if err != nil {
		return pullAuth{}, err
	}
	if owner.Status != ownerActive {
		s.recordUnauthenticated(ctx, d, family, via)
		return pullAuth{}, ErrPullDenied
	}
	// 暂停中的链接不给真实配置：套餐过期后只剩独立节点授权（pullGrantOnly）的也一样，
	// 否则后台暂停的订阅一过期，原链接又能拉到授权节点（私有 DoH 同走这里，pullPaused 被它拒绝）
	if (verdict == pullLive || verdict == pullGrantOnly) && row.PausedBy != nil {
		verdict = pullPaused
	}
	return pullAuth{row: row, owner: owner, verdict: verdict, token: token}, nil
}

// deliverableNodes 取这份订阅能拿的线路（拉取与私有 DoH 同一口径）。返回的切片可能被缓存共享，只读不改。
func (s *Service) deliverableNodes(ctx context.Context, row repo.PullRow, owner identitysvc.User, grantOnly bool) ([]render.Node, error) {
	admin := false
	if !grantOnly {
		var err error
		if admin, err = s.isAdmin(ctx, row.UserID); err != nil {
			return nil, err
		}
	}
	nodes, err := s.nodes.DeliverableNodes(ctx, NodeQuery{
		SubscriptionID: row.SubscriptionID, UserID: row.UserID, PlanID: row.PlanID, PlanVersionID: row.PlanVersionID,
		UserGroupID: owner.UserGroupID, Admin: admin, GrantOnly: grantOnly,
	})
	if err != nil {
		return nodes, err
	}
	// 内鬼组专用 SNI 模式：Reality 节点最后一个 server_name 只给组内账号，其他人分不到（只读 nodes，改动的线路换副本）
	if s.insiderGroupSNI() {
		nodes = render.WithGroupSNI(nodes, s.isInsider(row.UserID))
	}
	if !s.fakeLines(row.UserID) {
		if s.isInsider(row.UserID) {
			return nodes, nil
		}
		// 观察组：组内订阅命中的真地址换成本组诱饵（内鬼组账号不吃诱饵）
		return s.withWatchBait(row.SubscriptionID, nodes), nil
	}
	// 内鬼组：真线路只用来决定假线路的数量与名字，克隆出的假线路里没有任何真地址与真密钥（只读 nodes，返回新切片）
	return render.FakeNodes(insiderSeed(row.UserID), nodes), nil
}

// allowFetch 按凭据每小时的上限限流（成功与过期提示各算各的）；超限记一条 rate_limited 日志并交回 429。
// Redis 不可用时放行（普通层，见 pkg/ratelimit）。
func (s *Service) allowFetch(ctx context.Context, d *Delivery, perHour int, e fetchEntry, result string) error {
	rule := ratelimit.FixedWindow("sub_fetch_"+result, perHour, time.Hour)
	err := d.Limiter.Allow(ctx, rule, e.credID.String())
	if err == nil {
		return nil
	}
	var ee *errs.Error
	if errors.As(err, &ee) && ee.Code == errs.RateLimited {
		s.logFetch(ctx, d, e.with(FetchRateLimited, 0, 0))
	}
	return err
}

// userinfoOf 算 Subscription-Userinfo：总量 = 本期套餐额度（不限或没有配额行按 0）+ 这一行上送的量；
// 全部计入 download（我们只记总量，编一个上下行比例会让用户看到假数据）；expire 是到期时刻，永久（远期哨兵）不写，客户端显示不限时。
func userinfoOf(row repo.PullRow) Userinfo {
	u := Userinfo{Expire: expireUnix(row.PeriodEnd, row.Permanent)}
	var limit int64
	if row.TrafficLimit != nil {
		limit = *row.TrafficLimit
	}
	if row.TrafficConsumed != nil {
		u.Download = *row.TrafficConsumed
	}
	if row.TrafficBonus != nil && row.TrafficLimit != nil {
		limit += *row.TrafficBonus
	}
	u.Total = limit
	return u
}

// expireUnix 是给客户端看的到期 Unix 秒；永久（远期哨兵）为 0，不让用户看到「100 年后到期」。
func expireUnix(end time.Time, permanent bool) int64 {
	if permanent {
		return 0
	}
	return end.Unix()
}

// shownEnd 是给客户端看的到期时刻；永久为零值（渲染层按「长期有效」处理）。
func shownEnd(end time.Time, permanent bool) time.Time {
	if permanent {
		return time.Time{}
	}
	return end
}

// expireText 是导入页的到期日（站点时区，到日）；永久写「长期有效」。
func expireText(end time.Time, permanent bool, loc *time.Location) string {
	if permanent {
		return "长期有效"
	}
	return end.In(loc).Format("2006-01-02")
}

// etagOfSum 把摘要转成弱校验值（W/ + sha256 十六进制加引号）。
func etagOfSum(sum [32]byte) string {
	return `W/"` + hex.EncodeToString(sum[:]) + `"`
}

// etagOf 返回配置正文的弱校验值（W/ + sha256 十六进制加引号）。
// 用弱校验值是因为对外正文还带着随流量/时间变化的信息节点：配置等价但字节不完全相同，
// 强校验值会撒谎；条件请求只做弱比较，客户端照样能拿到 304。ETag 的启发性文字见 Pull。
func etagOf(body []byte) string {
	return etagOfSum(sha256.Sum256(body))
}

// etagMatches 按 RFC 9110 比较 If-None-Match：逗号分隔可多项、允许 W/ 弱前缀与 *。
// 两侧都去掉 W/ 再比：我们发弱校验值，客户端回传时可能写 W/"…"、也可能只回 "…"，两种都要命中。
func etagMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	want := normalizedETag(etag)
	for _, raw := range strings.Split(header, ",") {
		candidate := strings.TrimSpace(raw)
		if candidate == "*" {
			return true
		}
		if normalizedETag(candidate) == want {
			return true
		}
	}
	return false
}

// normalizedETag 去掉弱校验值前缀 W/ 与两侧空白，供弱比较用。
func normalizedETag(v string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "W/"))
}

// pathPrefix 取订阅路径前缀：进程里有就用，没有就经 settings 读（没有时 settings 生成并落库）后留下。
func (s *Service) pathPrefix(ctx context.Context, d *Delivery) (string, error) {
	if p := s.prefix.Load(); p != nil {
		return *p, nil
	}
	cfg, err := d.Settings.SubscriptionDelivery(ctx)
	if err != nil {
		return "", err
	}
	p := cfg.PathPrefix
	s.prefix.Store(&p)
	return p, nil
}

// matchPrefix 用定时安全比较核对路径前缀：前缀不保密，但逐字节比对会泄露「猜对了几位」。
func (s *Service) matchPrefix(ctx context.Context, d *Delivery, prefix string) (bool, error) {
	if prefix == "" {
		return false, nil
	}
	want, err := s.pathPrefix(ctx, d)
	if err != nil {
		return false, err
	}
	return want != "" && hmac.Equal([]byte(want), []byte(prefix)), nil
}

// linkURL 拼订阅链接：公开地址 / 前缀 / 令牌。
func linkURL(base, prefix, token string) string {
	return strings.TrimRight(base, "/") + "/" + prefix + "/" + token
}

// renewalPageURL 是用户端里这一份的续费页（用户端在根 / 下发，hash 路由）。
func renewalPageURL(base string, subID uuid.UUID) string {
	return strings.TrimRight(base, "/") + "/#/checkout?renew=" + subID.String()
}

// siteLocation 是站点时区；名字无效时退回 UTC（站点设置写入时已校验，这里只兜底）。
func siteLocation(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil && name != "" {
		return loc
	}
	return time.UTC
}

// LegacyLinkEnabled 报告旧版（Xboard）订阅地址兼容是否打开：发布开关 release.subscription.legacy_link，
// 迁移 00186 按库里有没有从 Xboard 迁入的数据来种：有就开，新装的库关。
func (s *Service) LegacyLinkEnabled(ctx context.Context) (bool, error) {
	return s.settings.SwitchEnabled(ctx, settingssvc.SwitchReleaseLegacyLink)
}

// PathPrefix 取订阅路径前缀（旧版订阅地址兼容入口用：旧链接没有前缀，由入口补上再走同一条拉取）。
func (s *Service) PathPrefix(ctx context.Context) (string, error) {
	d, err := s.needDelivery()
	if err != nil {
		return "", err
	}
	return s.pathPrefix(ctx, d)
}
