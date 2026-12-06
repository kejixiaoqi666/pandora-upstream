package service

// 防御层的基础设施豁免（DEF-306）。来源有两种豁免，任何自动生成的处置规则都不得包含被豁免的地址：
//   - infra   自家服务器（servers 表里的公网地址），实时推导，不入表；
//   - manual  管理员登记的网段（自家中转、探针、合作机房；Komari 资产里的出口等），可带到期时间。
// 认证成功过的机房类来源不再自动豁免（2026-11-21 用户定）：要护着的真用户机房 IP 由管理员人工登记。
// 规则编译（P4）必须经 FilterDenyPrefixes 过一遍：它把与任一豁免重叠的前缀整条剔掉并报告原因。

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func authSourceRow(source string, c ipintel.Class) repo.AuthSourceRow {
	return repo.AuthSourceRow{Source: source, Kind: string(c.Kind), Confidence: string(c.Confidence), Domestic: c.Domestic,
		ASN: int64(c.ASN), ASName: c.ASName, Country: c.Country}
}

func classFromRow(r repo.AuthSourceRow) ipintel.Class {
	return ipintel.Class{Kind: ipintel.Kind(r.Kind), Confidence: ipintel.Confidence(r.Confidence), Domestic: r.Domestic,
		ASN: uint32(r.ASN), ASName: r.ASName, Country: r.Country} //nolint:gosec // ASN 入库前就是 uint32
}

const (
	// ActionDefenseExemptionCreate、ActionDefenseExemptionDelete 是豁免增删的审计动作（前端 ACTION_NAMES 要有同名项）。
	ActionDefenseExemptionCreate = "node.defense_exemption.create"
	ActionDefenseExemptionDelete = "node.defense_exemption.delete"

	// DefenseExemptionMax 是同时有效的人工豁免条数上限（防名单失控）。
	DefenseExemptionMax = 500
	// DefenseExemptionNoteMax 是备注的最大字数。
	DefenseExemptionNoteMax = 200
	// DefenseExemptionMaxLife 是人工豁免可设的最长到期时间。
	DefenseExemptionMaxLife = 366 * 24 * time.Hour

	exemptionV4MinBits = 16
	exemptionV6MinBits = 48
)

// ExemptionSource 是豁免的来源种类。
type ExemptionSource string

const (
	ExemptManual ExemptionSource = "manual"
	ExemptInfra  ExemptionSource = "infra"
)

// Exemption 是一条人工豁免。
type Exemption struct {
	ID        uuid.UUID
	Prefix    netip.Prefix
	Note      string
	CreatedAt time.Time
	ExpiresAt *time.Time
	// Active 为假表示已过期（还在表里，等人清理或重新登记）。
	Active bool
}

// ExemptionOverview 是后台豁免页的读数。
type ExemptionOverview struct {
	Manual []Exemption
	// Infra 是自家服务器的公网地址（IPv6 写 /64），只读。
	Infra []string
	// Own 是「自己的机器」标记（不是豁免，见 defense_own.go）。
	Own []OwnSource
	// Hosts 是按域名的人工豁免（含已到期的），见 defense_exempt_host.go。
	Hosts []ExemptionHost
}

// sourcePrefix 把来源地址规整成豁免比对用的前缀：IPv4 是 /32，IPv6 是 /64（与设备键同口径）。
func sourcePrefix(a netip.Addr) netip.Prefix {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return netip.PrefixFrom(a, 32)
	}
	return netip.PrefixFrom(a, 64).Masked()
}

// exemptionSet 是一次比对用的豁免快照。
type exemptionSet struct {
	manual []Exemption
	infra  []netip.Prefix
	hosts  []hostExemption
}

// match 返回第一条与前缀重叠的豁免。优先级：infra、manual（先网段，后域名）。
func (e exemptionSet) match(p netip.Prefix) (ExemptionSource, string, bool) {
	for _, i := range e.infra {
		if i.Overlaps(p) {
			return ExemptInfra, "自家服务器 " + i.Addr().String(), true
		}
	}
	for _, m := range e.manual {
		if m.Prefix.Overlaps(p) {
			return ExemptManual, m.Prefix.String(), true
		}
	}
	for _, h := range e.hosts {
		if h.prefix.Overlaps(p) {
			return ExemptManual, "域名 " + h.host + "（" + h.prefix.Addr().String() + "）", true
		}
	}
	return "", "", false
}

func exemptionFromRow(r repo.ExemptionRow, now time.Time) (Exemption, bool) {
	p, err := netip.ParsePrefix(r.Prefix)
	if err != nil {
		return Exemption{}, false
	}
	ex := Exemption{ID: r.ID, Prefix: p, Note: r.Note, CreatedAt: r.CreatedAt.UTC(), Active: r.ExpiresAt == nil || r.ExpiresAt.After(now)}
	if r.ExpiresAt != nil {
		t := r.ExpiresAt.UTC()
		ex.ExpiresAt = &t
	}
	return ex, true
}

// loadExemptions 读当前有效的豁免（自家服务器与有效的人工豁免）。
func (s *Service) loadExemptions(ctx context.Context, now time.Time) (exemptionSet, error) {
	var set exemptionSet
	rows, err := s.repo.ListExemptions(ctx)
	if err != nil {
		return set, err
	}
	for _, r := range rows {
		if ex, ok := exemptionFromRow(r, now); ok && ex.Active {
			set.manual = append(set.manual, ex)
		}
	}
	hosts, err := s.repo.ListExemptionHosts(ctx)
	if err != nil {
		return set, err
	}
	for _, r := range hosts {
		h := exemptionHostFromRow(r, now)
		if !h.Active {
			continue
		}
		for _, a := range h.Addrs {
			set.hosts = append(set.hosts, hostExemption{host: h.Hostname, prefix: sourcePrefix(a)})
		}
	}
	addrs, err := s.nodes.DefenseInfraAddrs(ctx)
	if err != nil {
		return set, err
	}
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err == nil {
			set.infra = append(set.infra, sourcePrefix(ip))
		}
	}
	return set, nil
}

// ExemptionOverview 返回人工豁免与自家服务器地址。
func (s *Service) ExemptionOverview(ctx context.Context) (ExemptionOverview, error) {
	now := s.clock().UTC()
	rows, err := s.repo.ListExemptions(ctx)
	if err != nil {
		return ExemptionOverview{}, err
	}
	out := ExemptionOverview{}
	for _, r := range rows {
		if ex, ok := exemptionFromRow(r, now); ok {
			out.Manual = append(out.Manual, ex)
		}
	}
	addrs, err := s.nodes.DefenseInfraAddrs(ctx)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		p := sourcePrefix(ip)
		txt := p.Addr().String()
		if p.Addr().Is6() {
			txt = p.String()
		}
		if !seen[txt] {
			seen[txt] = true
			out.Infra = append(out.Infra, txt)
		}
	}
	sort.Strings(out.Infra)
	if out.Own, err = s.listOwnSources(ctx); err != nil {
		return out, err
	}
	if out.Hosts, err = s.listExemptionHosts(ctx, now); err != nil {
		return out, err
	}
	return out, nil
}

// DefenseExemptionInput 是新增人工豁免的内容。
type DefenseExemptionInput struct {
	Prefix    string
	Note      string
	ExpiresAt *time.Time
}

// parseExemptionPrefix 接受 CIDR 或单个地址，返回规整后的前缀；太宽（IPv4 短于 /16、IPv6 短于 /48）报错。
func parseExemptionPrefix(raw string) (netip.Prefix, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return netip.Prefix{}, "必填：网段（如 203.0.113.0/24）或单个地址"
	}
	var p netip.Prefix
	if strings.Contains(raw, "/") {
		var err error
		if p, err = netip.ParsePrefix(raw); err != nil {
			return netip.Prefix{}, "不是合法的网段，写成 203.0.113.0/24 或 2001:db8::/48"
		}
	} else {
		a, err := netip.ParseAddr(raw)
		if err != nil {
			return netip.Prefix{}, "不是合法的地址或网段"
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	a := p.Addr().Unmap().WithZone("")
	bits := p.Bits()
	if p.Addr().Is4In6() {
		bits -= 96
		if bits < 0 {
			return netip.Prefix{}, "不是合法的网段"
		}
	}
	p = netip.PrefixFrom(a, bits).Masked()
	if p.Addr().Is4() && p.Bits() < exemptionV4MinBits {
		return netip.Prefix{}, "IPv4 网段不能比 /16 更宽，豁免范围太大等于关掉策略"
	}
	if p.Addr().Is6() && p.Bits() < exemptionV6MinBits {
		return netip.Prefix{}, "IPv6 网段不能比 /48 更宽，豁免范围太大等于关掉策略"
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return netip.Prefix{}, "只能豁免公网地址"
	}
	return p, ""
}

// CreateExemption 新增一条人工豁免：校验、去重、限条数、写审计，一个事务。
// 备注选填（11-10 起），写了进审计。
func (s *Service) CreateExemption(ctx context.Context, in DefenseExemptionInput) (Exemption, error) {
	now := s.clock().UTC().Truncate(time.Microsecond)
	fields := map[string]string{}
	p, msg := parseExemptionPrefix(in.Prefix)
	if msg != "" {
		fields["prefix"] = msg
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > DefenseExemptionNoteMax {
		fields["note"] = "备注最多 200 字"
	}
	var exp *time.Time
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC().Truncate(time.Microsecond)
		switch {
		case !t.After(now):
			fields["expires_at"] = "到期时间必须在未来"
		case t.After(now.Add(DefenseExemptionMaxLife)):
			fields["expires_at"] = "到期时间最长一年；长期豁免请不填到期时间"
		default:
			exp = &t
		}
	}
	if len(fields) > 0 {
		return Exemption{}, errs.Invalid(fields)
	}
	var by *uuid.UUID
	if pr, ok := authn.From(ctx); ok {
		id := pr.UserID
		by = &id
	}
	row := repo.ExemptionRow{ID: uuid.New(), Prefix: p.String(), Note: note, CreatedBy: by, CreatedAt: now, ExpiresAt: exp}
	var out Exemption
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		active, err := s.activeExemptionCount(ctx, now)
		if err != nil {
			return err
		}
		if active >= DefenseExemptionMax {
			return errs.Newf(errs.Conflict, "人工豁免已达上限，请先清理不用的")
		}
		ok, err := s.repo.InsertExemption(ctx, row)
		if err != nil {
			return err
		}
		if !ok {
			return errs.Invalid(map[string]string{"prefix": "这个网段已经在豁免名单里"})
		}
		data := map[string]any{"prefix": row.Prefix, "reason": note}
		if exp != nil {
			data["expires_at"] = exp.Format(time.RFC3339)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{Action: ActionDefenseExemptionCreate, ResourceType: "node_defense_exemption", ResourceID: &row.ID, Data: data}); err != nil {
			return err
		}
		out, _ = exemptionFromRow(row, now)
		return nil
	})
	if err != nil {
		return Exemption{}, err
	}
	return out, nil
}

// DeleteExemption 删一条人工豁免（网段或域名，按 id 先查网段表再查域名表）并写审计；不存在返回 404。note 是删的原因，必填并进审计。
func (s *Service) DeleteExemption(ctx context.Context, id uuid.UUID, note string) error {
	reason, err := requireDefenseReason("撤销豁免", note)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.DeleteExemption(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			hit, err := s.deleteExemptionHost(ctx, id, reason)
			if err != nil {
				return err
			}
			if !hit {
				return errs.New(errs.NotFound)
			}
			return nil
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseExemptionDelete, ResourceType: "node_defense_exemption", ResourceID: &id,
			Data: map[string]any{"prefix": row.Prefix, "added_note": row.Note, "reason": reason},
		})
	})
}

// DroppedPrefix 是被豁免挡掉的候选前缀与原因。
type DroppedPrefix struct {
	Prefix netip.Prefix
	Source ExemptionSource
	Reason string
}

// FilterDenyPrefixes 是规则编译的必经一步：候选的封禁前缀里只要与任何豁免（自家服务器、有效的人工豁免）
// 重叠，整条剔掉并返回原因；读豁免失败时返回错误，调用方必须放弃这次编译（宁可不封，不能带着不完整的豁免去封）。
func (s *Service) FilterDenyPrefixes(ctx context.Context, candidates []netip.Prefix) (kept []netip.Prefix, dropped []DroppedPrefix, err error) {
	set, err := s.loadExemptions(ctx, s.clock().UTC())
	if err != nil {
		return nil, nil, err
	}
	for _, c := range candidates {
		c = c.Masked()
		if src, why, hit := set.match(c); hit {
			dropped = append(dropped, DroppedPrefix{Prefix: c, Source: src, Reason: why})
			continue
		}
		kept = append(kept, c)
	}
	return kept, dropped, nil
}
