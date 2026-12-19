package service

// 规则包的编译与签发（DEF-401/406）：把生效的显式规则和策略预置（国内机房 ASN）编译成一个签名的整包快照，
// 存库，并推进配置纪元让在线节点收到。
//
// 安全约束（缺一不可，各有测试）：
//   - 每个候选封禁前缀都过 FilterDenyPrefixes：与自家服务器、人工豁免、最近认证成功的来源重叠的整条剔掉；
//     读豁免失败整次编译放弃，旧规则包原样保留（宁可不封，不能带着不完整的豁免去封）。
//   - 策略前缀编译时先把豁免整段切掉（ipintel.Table.Prefixes 的 exclude），再过 FilterDenyPrefixes 兜底。
//   - 编译结果没变（规则指纹相同）且最近 6 小时内签发过，就不重复发；超过 6 小时会重发一次，让节点上的剩余 TTL 重新对齐。
//   - 编译任何一步出错都不动库里的旧包；节点本来就会在规则 TTL 到期后自己放行（I6）。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/nodeapi/defrules"
)

const (
	// PolicyCNDatacenter 是预置策略「国内机房 ASN」的键。
	PolicyCNDatacenter = "cn_datacenter"

	policyRuleIDBase  uint64 = 1 << 40 // 策略规则的 id 从这里往上数，显式规则用库里的自增 id，两者不会相撞
	policyMaxPrefixes        = 60000   // 策略展开出来的前缀数上限；超过就整个策略不下发（不下发半份）
	policyRuleTTL            = 24 * time.Hour
	bundleReissue            = 6 * time.Hour
	policyV4Min              = 12 // 比这更宽的策略前缀拆成 /12 再下发（节点收的前缀不能比 /8 更宽，宽的拆开更稳）
	policyV6Min              = 24
)

// compileInputs 是一次编译用到的全部输入；要不要出新包看编译结果的指纹（compiledBundle.contentHash）。
type compileInputs struct {
	rules      []repo.DefenseRuleRow
	policyMode string
	table      *ipintel.Table
	tableSHA   string
	exempt     exemptionSet
	// 灰名单（DEF-602）：策略模式为 off 时不收集，旧版节点因此不会收到它们不认识的 Grey 规则
	greyMode string
	grey     []greyCand
	greyNote []string
}

func (e exemptionSet) prefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(e.infra)+len(e.manual))
	out = append(out, e.infra...)
	for _, m := range e.manual {
		out = append(out, m.Prefix)
	}
	return out
}

func (s *Service) gatherCompileInputs(ctx context.Context, now time.Time) (compileInputs, error) {
	var in compileInputs
	var err error
	if in.rules, err = s.repo.ActiveDefenseRules(ctx, now); err != nil {
		return in, err
	}
	pol, ok, err := s.repo.GetDefensePolicy(ctx, PolicyCNDatacenter)
	if err != nil {
		return in, err
	}
	in.policyMode = DefenseModeOff
	if ok {
		in.policyMode = pol.Mode
	}
	if in.exempt, err = s.loadExemptions(ctx, now); err != nil {
		return in, err
	}
	gp, ok, err := s.repo.GetDefensePolicy(ctx, PolicyGreylist)
	if err != nil {
		return in, err
	}
	in.greyMode = DefenseModeOff
	if ok {
		in.greyMode = gp.Mode
	}
	if in.greyMode != DefenseModeOff {
		in.grey, in.greyNote = s.greyCandidates(ctx, now)
	}
	if in.policyMode != DefenseModeOff {
		if tbl, sha := s.nodes.DefenseIntelTable(ctx); tbl != nil {
			in.table, in.tableSHA = tbl, sha
		}
	}
	return in, nil
}

// contentHash 是编译结果的指纹：只看真正会下发给节点的规则，输入里与结果无关的变化（比如新认证成功的来源落在
// 策略覆盖范围之外）不会让指纹变，也就不会出新包。显式规则的 TTL 是「到期时刻减现在」，每分钟都在变，
// 所以指纹里用绝对到期时刻；永久规则下发时截到 30 天，「现在 + 30 天」每次都变，指纹里只记「永久」，
// 否则每次编译都重签整包（6 小时一次的续满由 bundleReissue 管）。策略与灰名单规则的 TTL 是常量，直接用。签名密钥进指纹，换钥后必须出新包。
func (cb compiledBundle) contentHash(keyID string, now time.Time) []byte {
	h := sha256.New()
	var b8 [8]byte
	w := func(s string) {
		binary.BigEndian.PutUint64(b8[:], uint64(len(s)))
		h.Write(b8[:])
		h.Write([]byte(s))
	}
	w("pandora-defense-bundle-v2")
	w(keyID)
	for _, r := range cb.rules {
		ttl := strconv.FormatInt(int64(r.TTL), 10)
		switch {
		case cb.permanent[r.ID]:
			ttl = "permanent"
		case r.ID < policyRuleIDBase:
			ttl = "at:" + strconv.FormatInt(now.Add(r.TTL).UnixNano(), 10)
		}
		w(strconv.Itoa(int(r.Op)) + "|" + strconv.Itoa(int(r.Level)) + "|" + r.Prefix.String() + "|" + ttl + "|" + strconv.FormatUint(r.ID, 10) + "|" + strconv.Itoa(int(r.Reason)))
	}
	return h.Sum(nil)
}

// compiledBundle 是编译结果。
type compiledBundle struct {
	rules     []defrules.Rule
	permanent map[uint64]bool // 永久规则的 ID
	manual    int
	auto      int
	policy    int
	grey      int
	skipped   int
	notes     []string
}

func matchCNDatacenter(i ipintel.Info) bool {
	return policyBlocks(ipintel.Classify(ipintel.Input{Found: true, ASN: i.ASN, ASName: i.Name, Country: i.Country}))
}

// policyBlocks 是「封国内机房」策略封谁的唯一口径：把握高的国内机房（云厂商）。误判回放的门禁与风险等级也按它算（defense_replay.go）。
func policyBlocks(c ipintel.Class) bool {
	return c.Kind == ipintel.KindDatacenter && c.Confidence == ipintel.ConfHigh && c.Domestic
}

// compile 把输入编译成规则列表。任何错误（尤其是读豁免失败）都向上抛，调用方放弃本次。
func (s *Service) compile(ctx context.Context, in compileInputs, now time.Time) (compiledBundle, error) {
	var out compiledBundle
	// 显式规则（同一前缀可以同时有 L4 与 L5，所以按规则行逐条处理，只把去重后的前缀送去核对豁免）
	type parsed struct {
		row repo.DefenseRuleRow
		p   netip.Prefix
	}
	var rows []parsed
	var cands []netip.Prefix
	seen := map[netip.Prefix]bool{}
	for _, r := range in.rules {
		p, err := netip.ParsePrefix(r.Prefix)
		if err != nil {
			out.skipped++
			continue
		}
		p = p.Masked()
		rows = append(rows, parsed{r, p})
		if !seen[p] {
			seen[p] = true
			cands = append(cands, p)
		}
	}
	kept, dropped, err := s.FilterDenyPrefixes(ctx, cands)
	if err != nil {
		return out, fmt.Errorf("读豁免失败，放弃本次编译: %w", err)
	}
	keptSet := make(map[netip.Prefix]bool, len(kept))
	for _, p := range kept {
		keptSet[p] = true
	}
	droppedWhy := make(map[netip.Prefix]string, len(dropped))
	for _, d := range dropped {
		droppedWhy[d.Prefix] = d.Reason
	}
	explicit := make(map[netip.Prefix]struct{}, len(kept))
	for _, pr := range rows {
		r, p := pr.row, pr.p
		if !keptSet[p] {
			out.skipped++
			out.notes = append(out.notes, fmt.Sprintf("规则 #%d 与豁免重叠，未下发（%s）", r.ID, droppedWhy[p]))
			continue
		}
		ttl := r.ExpiresAt.Sub(now).Truncate(time.Second)
		if ttl < defrules.MinTTL {
			continue // 马上到期，不值得下发
		}
		ttl = min(ttl, defrules.MaxTTL)
		out.rules = append(out.rules, defrules.Rule{Op: defrules.Deny, Level: uint8(r.Level), Prefix: p, TTL: ttl, ID: uint64(r.ID), Reason: uint16(r.Reason)}) //nolint:gosec // 库里 CHECK 限定级别 4/5
		explicit[p] = struct{}{}
		if r.Permanent {
			if out.permanent == nil {
				out.permanent = map[uint64]bool{}
			}
			out.permanent[uint64(r.ID)] = true //nolint:gosec // 自增 id 为正
		}
		if r.Origin == RuleOriginManual {
			out.manual++
		} else {
			out.auto++
		}
	}
	// 策略
	if in.policyMode != DefenseModeOff {
		if err := s.compilePolicy(ctx, in, explicit, &out); err != nil {
			return out, err
		}
	}
	if in.greyMode != DefenseModeOff {
		out.notes = append(out.notes, in.greyNote...)
		if err := s.compileGrey(ctx, in, &out); err != nil {
			return out, err
		}
	}
	if len(out.rules) > defrules.MaxRules {
		return out, fmt.Errorf("规则共 %d 条，超过单包上限 %d", len(out.rules), defrules.MaxRules)
	}
	sort.Slice(out.rules, func(i, j int) bool { return out.rules[i].ID < out.rules[j].ID })
	return out, nil
}

func (s *Service) compilePolicy(ctx context.Context, in compileInputs, explicit map[netip.Prefix]struct{}, out *compiledBundle) error {
	if in.table == nil {
		out.notes = append(out.notes, "国内机房策略已开启，但 IP 情报数据还没加载，本次不下发策略前缀")
		return nil
	}
	pre, complete := in.table.Prefixes(matchCNDatacenter, in.exempt.prefixes(), policyMaxPrefixes)
	if !complete {
		out.notes = append(out.notes, fmt.Sprintf("国内机房策略展开的前缀超过 %d 条，本次不下发策略前缀（不下发半份）", policyMaxPrefixes))
		return nil
	}
	pre = splitWide(pre)
	// 已被显式规则整段覆盖的策略前缀不再重复下发：显式规则更窄或相等时按最长前缀匹配本来就会命中它。
	var uncovered []netip.Prefix
	for _, p := range pre {
		if !p.Addr().IsGlobalUnicast() || p.Addr().IsPrivate() {
			out.skipped++
			continue
		}
		if coveredBy(p, explicit) {
			continue
		}
		uncovered = append(uncovered, p)
	}
	kept, dropped, err := s.FilterDenyPrefixes(ctx, uncovered)
	if err != nil {
		return fmt.Errorf("读豁免失败，放弃本次编译: %w", err)
	}
	if len(dropped) > 0 {
		out.skipped += len(dropped)
		out.notes = append(out.notes, fmt.Sprintf("策略前缀里有 %d 条在最终核对时与新出现的豁免重叠，已剔除", len(dropped)))
	}
	reason := uint16(RuleReasonPolicyCN)
	if in.policyMode == DefenseModeMonitor {
		reason |= defrules.ReasonObserve
	}
	for i, p := range kept {
		out.rules = append(out.rules, defrules.Rule{Op: defrules.Deny, Level: DefenseLevelTemp, Prefix: p, TTL: policyRuleTTL, ID: policyRuleIDBase + uint64(i) + 1, Reason: reason}) //nolint:gosec // i 是切片下标，非负
	}
	out.policy = len(kept)
	return nil
}

// coveredBy 报告 p 是否被集合里某个（相等或更宽的）前缀包含。
func coveredBy(p netip.Prefix, set map[netip.Prefix]struct{}) bool {
	if len(set) == 0 {
		return false
	}
	for b := p.Bits(); b >= 0; b-- {
		if q, err := p.Addr().Prefix(b); err == nil {
			if _, ok := set[q]; ok {
				return true
			}
		}
	}
	return false
}

// splitWide 把比策略下限更宽的前缀拆成下限宽度的若干条；宽过协议下限（IPv4 /8、IPv6 /16）的不要。
func splitWide(in []netip.Prefix) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		min4, min6 := policyV4Min, policyV6Min
		switch {
		case p.Addr().Is4() && p.Bits() >= policyV4Min, p.Addr().Is6() && p.Bits() >= policyV6Min:
			out = append(out, p)
		case p.Addr().Is4() && p.Bits() >= defrules.MinPrefix4, p.Addr().Is6() && p.Bits() >= defrules.MinPrefix6:
			target := min4
			if p.Addr().Is6() {
				target = min6
			}
			out = appendSplit(out, p, target)
		}
	}
	return out
}

func appendSplit(out []netip.Prefix, p netip.Prefix, target int) []netip.Prefix {
	if p.Bits() >= target {
		return append(out, p)
	}
	a := p.Addr()
	step := 1 << uint(target-p.Bits()) //nolint:gosec // 上面已判 target > Bits，差在 (0, 128]
	for i := 0; i < step; i++ {
		sub := netip.PrefixFrom(addToPrefix(a, p.Bits(), target, i), target)
		out = append(out, sub)
	}
	return out
}

// addToPrefix 返回在 [bits, target) 这几位上写入 idx 之后的地址。
func addToPrefix(a netip.Addr, bits, target, idx int) netip.Addr {
	raw := a.As16()
	off := 0
	if a.Is4() {
		off = 96
	}
	for k := 0; k < target-bits; k++ {
		bitPos := off + bits + k
		if idx>>(uint(target-bits-1-k))&1 == 1 { //nolint:gosec // k < target-bits，移位量非负
			raw[bitPos/8] |= 1 << uint(7-bitPos%8) //nolint:gosec // bitPos%8 在 [0, 7]
		}
	}
	if a.Is4() {
		return netip.AddrFrom4([4]byte(raw[12:16]))
	}
	return netip.AddrFrom16(raw)
}

// PublishResult 是一次签发的结果。
type PublishResult struct {
	Seq     int64
	Rules   int
	Changed bool
}

// PublishDefenseRules 编译并（需要时）签发新规则包。幂等：内容没变且最近签发过就什么都不做。
// 签名密钥不可用、读豁免失败、编译出错都返回错误，库里的旧包不动。
func (s *Service) PublishDefenseRules(ctx context.Context) (PublishResult, error) {
	sg, err := s.signer(ctx)
	if err != nil {
		return PublishResult{}, err
	}
	var res PublishResult
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.LockDefenseCompile(ctx); err != nil {
			return err
		}
		now := s.clock().UTC().Truncate(time.Second)
		if _, err := s.repo.ExpireDefenseRules(ctx, now); err != nil {
			return err
		}
		in, err := s.gatherCompileInputs(ctx, now)
		if err != nil {
			return err
		}
		prev, havePrev, err := s.repo.GetDefenseBundle(ctx)
		if err != nil {
			return err
		}
		cb, err := s.compile(ctx, in, now)
		if err != nil {
			return err
		}
		hash := cb.contentHash(sg.keyID, now)
		if havePrev && bytes.Equal(prev.ContentHash, hash) && now.Sub(prev.IssuedAt) < bundleReissue {
			res = PublishResult{Seq: prev.Seq, Rules: int(prev.RuleCount)}
			return nil
		}
		if !havePrev && len(cb.rules) == 0 {
			return nil // 从来没有规则：没有什么要告诉节点的
		}
		seq := int64(1)
		if havePrev {
			seq = prev.Seq + 1
		}
		raw, err := defrules.Encode(defrules.Bundle{Kind: defrules.Snapshot, Seq: uint64(seq), Issued: now, Rules: cb.rules}) //nolint:gosec // seq ≥ 1
		if err != nil {
			return fmt.Errorf("编码规则包: %w", err)
		}
		notes, _ := json.Marshal(append([]string{}, cb.notes...))
		ok, err := s.repo.SaveDefenseBundle(ctx, repo.DefenseBundleRow{
			Seq: seq, ContentHash: hash, Bundle: raw, Signature: sg.sign(raw), KeyID: sg.keyID, IssuedAt: now,
			RuleCount: int32(len(cb.rules)), ManualCount: int32(cb.manual), AutoCount: int32(cb.auto), PolicyCount: int32(cb.policy), //nolint:gosec // 规则数受策略、灰名单与在途规则上限约束，远小于 int32
			SkippedCount: int32(cb.skipped), PolicyMode: in.policyMode, Notes: string(notes), //nolint:gosec // 同上
		})
		if err != nil {
			return err
		}
		if !ok {
			return errs.Newf(errs.Conflict, "规则包序号已被别的实例推进，稍后重试")
		}
		res = PublishResult{Seq: seq, Rules: len(cb.rules), Changed: true}
		s.nodes.MarkConfigChanged(ctx)
		return nil
	})
	return res, err
}

// DefenseBundleInfo 是当前规则包的摘要（后台显示、会话下发用）。
type DefenseBundleInfo struct {
	Seq        int64
	KeyID      string
	PublicKey  []byte
	IssuedAt   time.Time
	Rules      int
	Manual     int
	Auto       int
	Policy     int
	Skipped    int
	PolicyMode string
	Notes      []string
	Bundle     []byte
	Signature  []byte
}

// CurrentDefenseBundle 读最近签发的规则包；还没有返回 ok=false。会话下发和后台摘要都用它。
func (s *Service) CurrentDefenseBundle(ctx context.Context) (DefenseBundleInfo, bool, error) {
	row, ok, err := s.repo.GetDefenseBundle(ctx)
	if err != nil || !ok {
		return DefenseBundleInfo{}, false, err
	}
	key, ok, err := s.repo.GetDefenseSigningKey(ctx)
	if err != nil || !ok {
		return DefenseBundleInfo{}, false, err
	}
	info := DefenseBundleInfo{
		Seq: row.Seq, KeyID: row.KeyID, PublicKey: key.PublicKey, IssuedAt: row.IssuedAt.UTC(), Rules: int(row.RuleCount),
		Manual: int(row.ManualCount), Auto: int(row.AutoCount), Policy: int(row.PolicyCount), Skipped: int(row.SkippedCount),
		PolicyMode: row.PolicyMode, Bundle: row.Bundle, Signature: row.Signature,
	}
	_ = json.Unmarshal([]byte(row.Notes), &info.Notes)
	return info, true, nil
}
