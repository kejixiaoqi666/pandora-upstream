package service

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// distinctWindow 是「同一令牌的不同来源 IP 数」的统计窗口。
const distinctWindow = 24 * time.Hour

// UseRedis 接上 Redis：用 HyperLogLog 数同一令牌 24 小时内的不同来源 IP（评分的一条线索）。nil 时这条线索不加分。
func (s *Service) UseRedis(r redis.Cmdable) { s.redis = r }

// 同一（令牌，来源 IP）短时间内重复拉取很常见（客户端定时更新）：5 分钟内不再问 Redis，直接用上次的估计数。
// 新来源 IP 第一次出现必然走 Redis，所以「不同 IP 数」增长不会被缓存挡住；表满了整体清空，内存有上限。
const (
	distinctMemoTTL = 5 * time.Minute
	distinctMemoMax = 50000
)

type distinctMemo struct {
	n   int
	exp time.Time
}

// distinctIPs 把这次的来源 IP 记进令牌的 HLL，返回当前不同 IP 的估计数；失败返回 0（不加分，不挡请求）。
func (s *Service) distinctIPs(ctx context.Context, hash, ip string) int {
	if s.redis == nil || hash == "" || ip == "" {
		return 0
	}
	ip = sourceNet(ip)
	memoKey := hash[:16] + "|" + ip
	now := s.clock()
	s.memoMu.Lock()
	m, ok := s.memo[memoKey]
	s.memoMu.Unlock()
	if ok && now.Before(m.exp) {
		return m.n
	}
	n := s.distinctFromRedis(ctx, hash, ip)
	if n > 0 {
		s.memoMu.Lock()
		if len(s.memo) >= distinctMemoMax {
			s.memo = make(map[string]distinctMemo, 1024)
		}
		s.memo[memoKey] = distinctMemo{n: n, exp: now.Add(distinctMemoTTL)}
		s.memoMu.Unlock()
	}
	return n
}

// sourceNet 把来源 IP 归到「一个家庭/一台设备」的粒度：IPv6 取 /64 前缀（隐私扩展会让同一台设备在 /64 里不停换地址，
// 按完整地址数会把一个人的手机数成几十个来源，误报泄露），IPv4 原样。解析不了的原样返回。
func sourceNet(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

func (s *Service) distinctFromRedis(ctx context.Context, hash, ip string) int {
	key := "guard:tip:" + hash[:16]
	pipe := s.redis.Pipeline()
	pipe.PFAdd(ctx, key, ip)
	pipe.Expire(ctx, key, distinctWindow)
	cnt := pipe.PFCount(ctx, key)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0
	}
	return int(cnt.Val())
}

// Check 判定一次请求，返回 DecisionPass / DecisionBlock / DecisionHoneypot；只有 enforce 模式下命中才不是放行。
// token 是订阅链接里的原始令牌（只用来算哈希，不落任何地方）；网站入口传空串。
//
// 顺序：任一 allow 名单命中直接放行；然后是名单（令牌、IP、UA 的 deny），按来源网络的开关，按来源 IP 的每分钟上限，
// 最后（只订阅）风险评分。每个请求都计数，命中的另记一条事件。
// 私有 DoH 与拉取同属订阅范围、也走这里；只看拉取的判定（空 UA、链接预览、脚本观察）不在这里做，见 CheckPull。
func (s *Service) Check(ctx context.Context, scope, ip, userAgent, token string) string {
	return s.check(ctx, scope, ip, userAgent, token, nil, false)
}

// CheckPull 判定一次订阅拉取（GET 订阅链接）：在 Check 之上多看 UA——空 UA 与聊天软件链接预览拒收、脚本类记观察。
// 私有 DoH 的客户端多数不带 UA，所以这几条只对拉取生效（11-29 曾因此误拦 DoH）。
// 返回的回调只在本次订阅成功下发（200 或 304）时调用，可能为 nil。
func (s *Service) CheckPull(ctx context.Context, ip, userAgent, token string) (string, func()) {
	var delivered func()
	decision := s.check(ctx, ScopeSubscription, ip, userAgent, token, &delivered, false)
	return decision, delivered
}

// CheckImportPage 判定浏览器打开订阅链接看导入页：同 CheckPull，只是不按链接预览拒收。导入页上没有节点，
// 聊天软件里点开链接的人（内置浏览器的 UA 与预览抓取器分不开）要能看到它；订阅正文照旧走 CheckPull。
func (s *Service) CheckImportPage(ctx context.Context, ip, userAgent, token string) (string, func()) {
	var delivered func()
	decision := s.check(ctx, ScopeSubscription, ip, userAgent, token, &delivered, true)
	return decision, delivered
}

// page 为真是导入页（CheckImportPage）：链接预览不拒收。
func (s *Service) check(ctx context.Context, scope, ip, userAgent, token string, delivered *func(), page bool) string {
	pull := delivered != nil
	// 我们自己的运维请求（带对了运维令牌）：不判、不计数、不进泄露与每日额度，总览与告警里都没有它
	if reqmeta.From(ctx).Ops {
		return DecisionPass
	}
	snap := s.snap.Load()
	sr := snap.scopes[scope]
	if sr == nil {
		return DecisionPass
	}
	pol := snap.policy[scope]
	addr, _ := netip.ParseAddr(ip)
	ua := strings.ToLower(userAgent)
	hash := ""
	if token != "" {
		hash = TokenHash(token)
	}

	scoring := snap.scoreObserve > 0 || snap.scoreHoneypot > 0 || snap.scoreBlock > 0
	isOwn := snap.ownIPs != nil && addr.IsValid() && snap.ownIPs.has(addr)
	distinct := 0
	if scope == ScopeSubscription && hash != "" && !isOwn && (scoring || snap.alertLeakIPs > 0) {
		distinct = s.distinctIPs(ctx, hash, ip)
		if snap.alertLeakIPs > 0 && distinct >= snap.alertLeakIPs {
			s.noteLeak(ctx, hash, ip, distinct)
		}
	}
	reason, detail, kind := "", "", kindBlock
	// 令牌放行与 IP 放行不可伪造，整体放行；UA 是调用方自己填的，放行 UA 只豁免 UA 相关的判定（UA 黑名单、评分里的 UA 分），
	// 其余（令牌与 IP 黑名单、来源网络、猜链接、按来源限流、评分里的来源分）照判。
	allowed := sr.ipAllow.has(addr)
	if hash != "" {
		_, tokOK := sr.tokAllow[hash]
		allowed = allowed || tokOK
	}
	uaTrusted := containsAny(ua, sr.uaAllow)
	lc := &lazyClass{s: s, addr: addr}
	// 限流与猜链接按「一个来源网络」计：IPv6 取 /64，同一 /64 里换地址换不到新额度
	src := sourceNet(ip)
	if !allowed {
		switch {
		case hash != "" && has(sr.tokDeny, hash):
			reason = ReasonTokenDeny
		case snap.ipDenied(sr, addr):
			reason = ReasonIPDeny
		case sr.ipAutoBan.has(addr):
			reason = ReasonAutoBan
		case !uaTrusted && containsAny(ua, sr.uaDeny):
			reason = ReasonUADeny
		case pull && hash != "" && strings.TrimSpace(ua) == "":
			reason = ReasonEmptyUA
		case pull && !page && hash != "" && !uaTrusted && isLinkPreview(ua):
			// 记下是哪家软件的预览（微信 / QQ / 钉钉……），后台一眼看出是用户把链接发进了聊天，不用逐条翻 UA
			reason = ReasonLinkPreview
			_, detail = classifyScanUA(userAgent)
		}
		if reason == "" && !isOwn && s.class != nil && addr.IsValid() && (pol.blockDC || pol.blockScanner) {
			reason, detail = s.classReason(ctx, pol, lc)
		}
		if reason == "" && scope == ScopeSubscription && snap.enumLimit > 0 && ip != "" {
			// 自家出口仍受猜链限制（放宽 2 倍以包容多用户偶发过期请求，防止内鬼挂自家节点暴力枚举令牌）
			enumThresh := snap.enumLimit
			if isOwn {
				// 封顶到计数表能记的个数，否则阈值 129 以上时自家出口永远到不了线
				enumThresh = min(snap.enumLimit*2, enumSetCap)
			}
			if s.enum.count(src, s.clock()) >= enumThresh {
				reason = ReasonTokenEnum
				s.scans.note(src, ip, s.clock())
			}
		}
		// 每日额度只数还没被前面拦下的拉取（被拦的本来就拉不到）；令牌放行名单整体豁免（allowed 已为真，到不了这里）
		if reason == "" && scope == ScopeSubscription && snap.dailyPullLimit > 0 && hash != "" && s.dailyPulls(ctx, hash) > snap.dailyPullLimit {
			reason = ReasonDailyQuota
		}
		if reason == "" && pol.ipPerMin > 0 && s.lim != nil && ip != "" {
			// 自家出口多人共用：整个出口按 2 倍限额共用一个桶（总量有上限，换令牌换不出新额度）；
			// 带令牌的再按「出口+令牌」限到正常额度，单个账号挂自家节点高频刷也会被拦
			rateLimit := pol.ipPerMin
			if isOwn {
				rateLimit = pol.ipPerMin * 2
			}
			if err := s.lim.Allow(ctx, ratelimit.PerMinute("guard_"+scope+"_ip", rateLimit), src); err != nil {
				reason = ReasonRateIP
			} else if isOwn && hash != "" {
				if err := s.lim.Allow(ctx, ratelimit.PerMinute("guard_"+scope+"_ip_token", pol.ipPerMin), src+":"+hash[:16]); err != nil {
					reason = ReasonRateIP
				}
			}
		}
		if reason == "" && scope == ScopeSubscription && scoring {
			reason, detail, kind = s.scoreReason(ctx, snap, userAgent, uaTrusted, addr, lc, distinct, isOwn)
		}
	}
	if reason == "" {
		// 只在本次成功下发后登记，沿用判定时的自家地址快照。未下发的请求不占队列，也不计入跳过次数。
		if pull && hash != "" && !allowed {
			*delivered = func() { s.noteCloudPull(snap, lc, ip) }
		}
		// 脚本类 UA 拉订阅：照常放行，只记一条观察（UA 可伪造，不拦、不预警）
		if pull && hash != "" && !allowed && !uaTrusted {
			if k, tool := classifyScanUA(userAgent); k == uaScript {
				return s.record(ctx, scope, VerdictObserve, DecisionPass, ReasonScriptUA, tool, ip, userAgent, hash)
			}
		}
		s.count(scope, VerdictPass, "")
		return DecisionPass
	}
	if scope == ScopeSubscription && kind == kindBlock && autoBanCounts[reason] {
		s.noteBad(snap, ip, reason)
	}

	enforce := snap.mode == ModeEnforce
	// 「已通过」只在人机验证配好时才算数：配置被撤掉以后，之前记下的通过不再放行，退回直接拦
	if enforce && scope == ScopeSite && pol.challenge && kind == kindBlock && challengeable(reason) && s.challengeAvailable(ctx) {
		if s.isSolved(ctx, ip) {
			s.count(scope, VerdictPass, "")
			return DecisionPass
		}
		return s.record(ctx, scope, VerdictChallenged, DecisionChallenge, reason, detail, ip, userAgent, hash)
	}
	verdict, decision := VerdictObserve, DecisionPass
	switch kind {
	case kindBlock:
		verdict = VerdictWouldBlock
		if enforce {
			verdict, decision = VerdictBlocked, DecisionBlock
		}
	case kindHoneypot:
		verdict = VerdictWouldHoneypot
		if enforce {
			verdict, decision = VerdictHoneypot, DecisionHoneypot
		}
	}
	s.noteBlockHit(snap, scope, decision, reason, ip, userAgent, hash)
	s.noteListHit(reason, scope, ip, decision)
	return s.record(ctx, scope, verdict, decision, reason, detail, ip, userAgent, hash)
}

// record 记一次命中：计数加一，另记一条事件（队列满了、或一分钟内同一条已记过就只计数，不挡请求），返回处置。
func (s *Service) record(ctx context.Context, scope, verdict, decision, reason, detail, ip, userAgent, hash string) string {
	s.count(scope, verdict, reason)
	if len(userAgent) > maxUALen {
		userAgent = userAgent[:maxUALen]
	}
	s.enqueueEvent(model.Event{At: s.clock(), RequestID: requestIDPtr(reqmeta.From(ctx).RequestID), Scope: scope, Verdict: verdict, Reason: reason, IP: ip, UserAgent: userAgent, TokenHash: hash, Detail: detail})
	return decision
}

// lazyClass 让一次判定里同一个来源只归一次类：来源网络开关与风险评分都要它，订阅热路径上不重复查表。
// 只在一次判定的单个 goroutine 里用，不加锁；调用前 s.class 非空。
type lazyClass struct {
	s    *Service
	addr netip.Addr
	cl   ipintel.Class
	done bool
}

func (l *lazyClass) get(ctx context.Context) ipintel.Class {
	if !l.done {
		l.cl, l.done = l.s.class.ClassifySource(ctx, l.addr), true
	}
	return l.cl
}

// classReason 按来源网络的性质判定；只认高把握的分类（名字里带 IDC 这类中把握的不动），分类宁可漏判也不误伤。
func (s *Service) classReason(ctx context.Context, pol scopePolicy, lc *lazyClass) (reason, detail string) {
	cl := lc.get(ctx)
	if cl.Confidence != ipintel.ConfHigh {
		return "", ""
	}
	name := cl.ASName
	if len(name) > 120 {
		name = name[:120]
	}
	switch {
	case pol.blockDC && cl.Kind == ipintel.KindDatacenter:
		return ReasonDatacenterIP, name
	case pol.blockScanner && cl.Kind == ipintel.KindScanner:
		return ReasonScannerIP, name
	}
	return "", ""
}

// scoreReason 算风险分并按分数线挑处置；detail 写「分数 + 命中的线索」。自家出口免除机房/多IP地点分，UA 行为异常分照算。
func (s *Service) scoreReason(ctx context.Context, snap *snapshot, rawUA string, uaTrusted bool, addr netip.Addr, lc *lazyClass, distinct int, ownExit bool) (reason, detail, kind string) {
	in := scoreInput{ua: rawUA, uaTrusted: uaTrusted, ownExit: ownExit}
	if !ownExit && s.class != nil && addr.IsValid() {
		in.class = lc.get(ctx)
	}
	if !ownExit {
		in.distinctIPs = distinct
	}
	total, why := score(in)
	reason, kind = scoreVerdict(total, snap.scoreObserve, snap.scoreHoneypot, snap.scoreBlock)
	if reason == "" {
		return "", "", ""
	}
	return reason, strconv.Itoa(total) + " 分：" + strings.Join(why, "、"), kind
}

func requestIDPtr(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func has(m map[string]struct{}, k string) bool {
	_, ok := m[k]
	return ok
}
