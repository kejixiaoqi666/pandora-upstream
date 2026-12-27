package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 名单类型、动作、范围、判定结果与原因。
const (
	KindIP    = "ip"
	KindUA    = "ua"
	KindToken = "token"

	ActionDeny  = "deny"
	ActionAllow = "allow"

	ScopeSubscription = "subscription"
	ScopeSite         = "site"
	ScopeAll          = "all"

	VerdictPass       = "pass"
	VerdictWouldBlock = "would_block"
	VerdictBlocked    = "blocked"
	// 评分：到了观察线只记录；蜜罐线给假订阅（监控模式只记「本应给」）
	VerdictObserve       = "observe"
	VerdictWouldHoneypot = "would_honeypot"
	VerdictHoneypot      = "honeypot"
	// 网站入口命中后被要求先过人机验证
	VerdictChallenged = "challenged"

	// Check 的返回：放行、拦截（订阅回伪装 404）、给假订阅
	DecisionPass     = "pass"
	DecisionBlock    = "block"
	DecisionHoneypot = "honeypot"
	// 要求先过人机验证（只网站入口）
	DecisionChallenge = "challenge"

	ModeMonitor = "monitor"
	ModeEnforce = "enforce"

	ReasonTokenDeny = "token_deny"
	ReasonIPDeny    = "ip_deny"
	ReasonUADeny    = "ua_deny"
	ReasonRateIP    = "rate_ip"
	// 猜链接：同一来源短时间试了很多个不存在的订阅令牌
	ReasonTokenEnum = "token_enum"
	// 来源网络的性质（分类来自 node 模块的 IP 情报）：机房 / 云厂商、公开的扫描器
	ReasonDatacenterIP = "datacenter_ip"
	ReasonScannerIP    = "scanner_ip"
	// 用户端只接受 IPv4（site_require_ipv4）：IPv6 来源被拒
	ReasonIPv6Rejected = "ipv6_rejected"
	// 风险评分：到了观察线 / 蜜罐线 / 拦截线
	ReasonScoreObserve  = "score_observe"
	ReasonScoreHoneypot = "score_honeypot"
	ReasonScoreBlock    = "score_block"
	// 同一订阅令牌今天拉取的次数超过了每日额度
	ReasonDailyQuota = "daily_quota"
	// 来源 IP 在自动临时封禁名单里（名单里手加的拦截仍是 ip_deny）
	ReasonAutoBan = "auto_ban"
	// 订阅拉取的 UA 是聊天 / 社交软件的链接预览抓取器（有人把订阅链接贴进了聊天）：直接拒收，只记拦截
	ReasonLinkPreview = "link_preview"
	// 订阅拉取没带 UA：直接拒收，只记拦截
	ReasonEmptyUA = "empty_ua"
	// 订阅拉取的 UA 是脚本 / 命令行 / 爬虫：照常放行，只记一条观察（详情写工具名）
	ReasonScriptUA = "script_ua"

	RuleSourceManual = "manual"
	RuleSourceAuto   = "auto"
)

// ipSet 是 IP 与网段的集合：单个地址走 map，网段按前缀长度分层，查一次只做「长度种数」次 map 查找。
type ipSet struct {
	addrs map[netip.Addr]struct{}
	nets  map[int]map[netip.Prefix]struct{}
	bits  []int // nets 里出现过的前缀长度，从长到短
}

func newIPSet() *ipSet {
	return &ipSet{addrs: map[netip.Addr]struct{}{}, nets: map[int]map[netip.Prefix]struct{}{}}
}

func (s *ipSet) add(value string) {
	if p, err := netip.ParsePrefix(value); err == nil {
		p = p.Masked()
		// /32、/128 就是单个地址：与裸 IP 存在一处，hasAddr 才能把它们当成同一条精确规则。
		// 不做 Unmap：::ffff:a.b.c.d/128 以前从不命中（查询先 Unmap），照旧不命中，免得一条沉睡的放行规则突然生效
		if p.IsSingleIP() {
			s.addrs[p.Addr()] = struct{}{}
			return
		}
		m := s.nets[p.Bits()]
		if m == nil {
			m = map[netip.Prefix]struct{}{}
			s.nets[p.Bits()] = m
		}
		m[p] = struct{}{}
		return
	}
	if a, err := netip.ParseAddr(value); err == nil {
		s.addrs[a.Unmap()] = struct{}{}
	}
}

func (s *ipSet) seal() {
	s.bits = s.bits[:0]
	for b := range s.nets {
		s.bits = append(s.bits, b)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(s.bits)))
}

// hasAddr 只认精确到单个地址的条目（裸 IP、/32、/128），不看网段。
func (s *ipSet) hasAddr(a netip.Addr) bool {
	if s == nil || !a.IsValid() {
		return false
	}
	_, ok := s.addrs[a.Unmap()]
	return ok
}

// ipDenied 判 IP 黑名单。自家机器的精确地址（ownExact）只认精确写到这个地址的拦截，按网段拉黑跳过它；
// 同网段的其他地址照拦。「自己的机器」里的网段标记和节点 IPv6 的 /64 不在 ownExact 里，照吃网段拉黑。
func (sn *snapshot) ipDenied(sr *scopeRules, a netip.Addr) bool {
	if sr == nil {
		return false
	}
	if sn.ownExact.hasAddr(a) {
		return sr.ipDeny.hasAddr(a)
	}
	return sr.ipDeny.has(a)
}

func (s *ipSet) has(a netip.Addr) bool {
	if s == nil || !a.IsValid() {
		return false
	}
	a = a.Unmap()
	if _, ok := s.addrs[a]; ok {
		return true
	}
	for _, b := range s.bits {
		p, err := a.Prefix(b)
		if err != nil {
			continue
		}
		if _, ok := s.nets[b][p]; ok {
			return true
		}
	}
	return false
}

// scopeRules 是某个范围（订阅或网站）里生效的全部名单。
type scopeRules struct {
	ipAllow, ipDeny *ipSet
	ipAutoBan       *ipSet   // 自动临时封禁（还没到期的）
	uaAllow, uaDeny []string // 小写子串
	tokAllow        map[string]struct{}
	tokDeny         map[string]struct{}
}

func newScopeRules() *scopeRules {
	return &scopeRules{
		ipAllow: newIPSet(), ipDeny: newIPSet(), ipAutoBan: newIPSet(),
		tokAllow: map[string]struct{}{}, tokDeny: map[string]struct{}{},
	}
}

// snapshot 是只读的判定快照，原子替换；热路径只读它，不查库。
// scopePolicy 是一个范围里除名单之外的策略：按来源 IP 的每分钟上限、按来源网络的两个开关。
type scopePolicy struct {
	ipPerMin     int
	blockDC      bool
	blockScanner bool
	challenge    bool // 命中后先要求人机验证（只网站范围用）
}

// snapshot 是只读的判定快照，原子替换；热路径只读它，不查库。
type snapshot struct {
	mode string
	// 评分线：0 = 这一档不启用
	scoreObserve, scoreHoneypot, scoreBlock int
	// 告警阈值：0 = 不告警
	alertHitsPerHour, alertLeakIPs int
	// 猜链接检测：同一来源 10 分钟内试了这么多个不存在的令牌就命中；0 = 不启用
	enumLimit int
	// 每日额度：同一订阅令牌一天（北京时间）最多拉这么多次；0 = 不限
	dailyPullLimit int
	// 自动临时封禁：同一来源 10 分钟内被拦 / 本应拦 autoBanHits 次就封 autoBanFor
	autoBan     bool
	autoBanHits int
	autoBanFor  time.Duration
	// blockReport：名单拦下带有效令牌的拉取时出拦截报告
	blockReport bool
	watermark   bool
	// insiderGroupSNI 是内鬼组专用 SNI 模式（设置 insider_group_sni）
	insiderGroupSNI bool
	requireIPv4     bool
	ownIPs          *ipSet
	// ownExact 是能确定是某一台自家机器的单个地址（只用 addrs），按网段拉黑时放行；见 loadOwnIPSet
	ownExact *ipSet
	// 只用于云来源告警汇总，不能据此放行或跳过告警。nil 表示这轮没能加载自家地址。
	ownNets map[netip.Prefix]bool
	policy  map[string]scopePolicy
	scopes  map[string]*scopeRules
}

func buildSnapshot(st model.Settings, rules []model.Rule) *snapshot {
	snap := &snapshot{
		mode: st.Mode, scoreObserve: st.ScoreObserve, scoreHoneypot: st.ScoreHoneypot, scoreBlock: st.ScoreBlock,
		alertHitsPerHour: st.AlertHitsPerHour, alertLeakIPs: st.AlertLeakIPs, enumLimit: st.SubEnumLimit, watermark: st.SubWatermark, insiderGroupSNI: st.InsiderGroupSNI, requireIPv4: st.SiteRequireIPv4,
		dailyPullLimit: st.SubDailyPullLimit, autoBan: st.AutoBan, autoBanHits: st.AutoBanHits, autoBanFor: time.Duration(st.AutoBanMinutes) * time.Minute, blockReport: st.BlockReport,
		ownIPs: newIPSet(), ownExact: newIPSet(),
		policy: map[string]scopePolicy{
			ScopeSubscription: {ipPerMin: st.SubIPPerMinute, blockDC: st.BlockDatacenter, blockScanner: st.BlockScanner},
			ScopeSite:         {ipPerMin: st.SiteIPPerMinute, blockDC: st.SiteBlockDatacenter, blockScanner: st.SiteBlockScanner, challenge: st.SiteChallenge},
		},
		scopes: map[string]*scopeRules{ScopeSubscription: newScopeRules(), ScopeSite: newScopeRules()},
	}
	for _, r := range rules {
		for name, sr := range snap.scopes {
			if r.Scope != ScopeAll && r.Scope != name {
				continue
			}
			sr.add(r)
		}
	}
	for _, sr := range snap.scopes {
		sr.ipAllow.seal()
		sr.ipDeny.seal()
		sr.ipAutoBan.seal()
	}
	return snap
}

func (s *Service) storeSnapshotWithOwn(ctx context.Context, st model.Settings, rules []model.Rule) {
	snap := buildSnapshot(st, rules)
	if ownSet, exact, oerr := s.loadOwnIPSet(ctx); oerr == nil {
		snap.ownIPs, snap.ownExact = ownSet, exact
		snap.ownNets = make(map[netip.Prefix]bool, len(exact.addrs))
		for a := range exact.addrs {
			snap.ownNets[cloudNetwork(a)] = true
		}
	} else {
		// 旧自有集只用于评分、限流这些放宽；放过网段拉黑的 ownExact 不沿用（留空），
		// 免得读库一直失败时已退役的机器一直免拦，代价是读库失败的这一轮自家机器照吃网段拉黑
		plog.From(ctx).Warn("重读守卫快照加载自有地址集合失败，本轮保留旧快照自有集、不豁免网段拉黑", zap.Error(oerr))
		if prev := s.snap.Load(); prev != nil && prev.ownIPs != nil {
			snap.ownIPs = prev.ownIPs
		}
	}
	s.snap.Store(snap)
}

func (sr *scopeRules) add(r model.Rule) {
	deny := r.Action == ActionDeny
	switch r.Kind {
	case KindIP:
		if deny && r.Source == RuleSourceAuto {
			sr.ipAutoBan.add(r.Value)
		} else if deny {
			sr.ipDeny.add(r.Value)
		} else {
			sr.ipAllow.add(r.Value)
		}
	case KindUA:
		if deny {
			sr.uaDeny = append(sr.uaDeny, r.Value)
		} else {
			sr.uaAllow = append(sr.uaAllow, r.Value)
		}
	case KindToken:
		if deny {
			sr.tokDeny[r.Value] = struct{}{}
		} else {
			sr.tokAllow[r.Value] = struct{}{}
		}
	}
}

func containsAny(ua string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(ua, n) {
			return true
		}
	}
	return false
}

// TokenHash 是令牌的 sha256 十六进制；名单里只存它，不存令牌明文。
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NormalizeRuleValue 校验并规整一条名单值：IP 或网段写成规范形式，UA 转小写（至少 2 个字符），
// 令牌可以填 64 位十六进制哈希，也可以填明文（转成哈希）。不合法返回 ok=false。
func NormalizeRuleValue(kind, raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", false
	}
	switch kind {
	case KindIP:
		if p, err := netip.ParsePrefix(v); err == nil {
			return p.Masked().String(), true
		}
		if a, err := netip.ParseAddr(v); err == nil {
			return a.Unmap().String(), true
		}
		return "", false
	case KindUA:
		v = strings.ToLower(v)
		if len([]rune(v)) < 2 || len(v) > 200 {
			return "", false
		}
		return v, true
	case KindToken:
		if len(v) == 64 && isHex(v) {
			return strings.ToLower(v), true
		}
		if len(v) < 8 || len(v) > 200 {
			return "", false
		}
		return TokenHash(v), true
	}
	return "", false
}

func isHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}
