package service

// 按域名的人工豁免（迁移 00180）：自家入口、中转多是动态 IP，按地址登记换 IP 就失效、旧地址还留在豁免里。
// 管理员登记域名，后台任务每 5 分钟解析一次（A / AAAA），解析出的公网地址与人工豁免同等参与规则编译（FilterDenyPrefixes）、
// 决策引擎与告警。解析失败保留上一次的地址（宁可多豁免几分钟，也不在 DNS 抖动时把自家入口放回去挨封）；地址集变了，
// 下一分钟的规则包签发自然把新地址剔出封禁、把旧地址放回。

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// exemptionHostResolveTimeout 是解析一个域名的时限。
	exemptionHostResolveTimeout = 10 * time.Second
	// exemptionHostAddrsMax 是一个域名最多收几个地址（多了说明不是自家入口，而是 CDN 之类，豁免它没有意义也有风险）。
	exemptionHostAddrsMax = 16
)

// netResolver 是解析域名用的解析器（系统 DNS）。
var netResolver = net.DefaultResolver

// lookupExemptionHost 解析域名；测试替换它。
var lookupExemptionHost = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return netResolver.LookupNetIP(ctx, "ip", host)
}

// ExemptionHost 是一条按域名的人工豁免。
type ExemptionHost struct {
	ID           uuid.UUID
	Hostname     string
	Note         string
	CreatedAt    time.Time
	ExpiresAt    *time.Time
	Addrs        []netip.Addr
	ResolvedAt   *time.Time
	ResolveError string
	Active       bool
}

// hostExemption 是一个域名解析出的单个地址在比对快照里的样子。
type hostExemption struct {
	host   string
	prefix netip.Prefix
}

func exemptionHostFromRow(r repo.ExemptionHostRow, now time.Time) ExemptionHost {
	h := ExemptionHost{ID: r.ID, Hostname: r.Hostname, Note: r.Note, CreatedAt: r.CreatedAt.UTC(), ResolveError: r.ResolveError,
		Active: r.ExpiresAt == nil || r.ExpiresAt.After(now)}
	if r.ExpiresAt != nil {
		t := r.ExpiresAt.UTC()
		h.ExpiresAt = &t
	}
	if r.ResolvedAt != nil {
		t := r.ResolvedAt.UTC()
		h.ResolvedAt = &t
	}
	for _, a := range r.Addrs() {
		if ip, err := netip.ParseAddr(a); err == nil {
			h.Addrs = append(h.Addrs, ip)
		}
	}
	return h
}

// normalizeExemptionHost 校验并规整域名：小写、去结尾点；必须是至少两段的完整域名，每段字母数字与连字符。
// 返回空串和原因表示不是合法域名。IP 地址与网段不算域名（由 parseExemptionPrefix 处理）。
func normalizeExemptionHost(raw string) (string, string) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if h == "" {
		return "", "必填：网段、单个地址或域名"
	}
	if len(h) > 253 {
		return "", "域名太长"
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return "", "写完整域名，如 entry.example.com"
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", "不是合法的域名"
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", "不是合法的域名"
			}
		}
	}
	if tld := labels[len(labels)-1]; strings.Trim(tld, "0123456789") == "" {
		return "", "不是合法的域名"
	}
	return h, ""
}

// LooksLikeExemptionHost 判断新增豁免的输入是不是域名：输入既不是地址也不是网段、但看起来像域名（含字母）。
func LooksLikeExemptionHost(raw string) bool {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "/") || strings.Contains(raw, ":") {
		return false
	}
	if _, err := netip.ParseAddr(raw); err == nil {
		return false
	}
	return strings.IndexFunc(raw, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }) >= 0
}

// usableExemptionAddrs 规整解析结果：只留公网单播地址，去重排序；IPv4 映射的 v6 还原成 v4。
func usableExemptionAddrs(in []netip.Addr) []netip.Addr {
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, a := range in {
		a = a.Unmap().WithZone("")
		if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || seen[a] {
			continue
		}
		// 198.18.0.0/15 是基准测试保留段，常见于本地代理的 fake-ip，解析到它说明结果不可信
		if a.Is4() && netip.MustParsePrefix("198.18.0.0/15").Contains(a) {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out
}

func sameAddrs(a, b []netip.Addr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// activeExemptionCount 数两张表里此刻有效的人工豁免（共用一个上限）。
func (s *Service) activeExemptionCount(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.repo.ListExemptions(ctx)
	if err != nil {
		return 0, err
	}
	hosts, err := s.repo.ListExemptionHosts(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.ExpiresAt == nil || r.ExpiresAt.After(now) {
			n++
		}
	}
	for _, h := range hosts {
		if h.ExpiresAt == nil || h.ExpiresAt.After(now) {
			n++
		}
	}
	return n, nil
}

// CreateExemptionHost 新增一条按域名的豁免：校验、去重、限条数、写审计，一个事务；建好后立刻解析一次（失败不影响登记，
// 后台任务会再试）。
func (s *Service) CreateExemptionHost(ctx context.Context, in DefenseExemptionInput) (ExemptionHost, error) {
	now := s.clock().UTC().Truncate(time.Microsecond)
	fields := map[string]string{}
	host, msg := normalizeExemptionHost(in.Prefix)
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
		return ExemptionHost{}, errs.Invalid(fields)
	}
	var by *uuid.UUID
	if pr, ok := authn.From(ctx); ok {
		id := pr.UserID
		by = &id
	}
	row := repo.ExemptionHostRow{ID: uuid.New(), Hostname: host, Note: note, CreatedBy: by, CreatedAt: now, ExpiresAt: exp}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		n, err := s.activeExemptionCount(ctx, now)
		if err != nil {
			return err
		}
		if n >= DefenseExemptionMax {
			return errs.Newf(errs.Conflict, "人工豁免已达上限，请先清理不用的")
		}
		ok, err := s.repo.InsertExemptionHost(ctx, row)
		if err != nil {
			return err
		}
		if !ok {
			return errs.Invalid(map[string]string{"prefix": "这个域名已经在豁免名单里"})
		}
		data := map[string]any{"hostname": host, "reason": note}
		if exp != nil {
			data["expires_at"] = exp.Format(time.RFC3339)
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionDefenseExemptionCreate, ResourceType: "node_defense_exemption_host", ResourceID: &row.ID, Data: data})
	})
	if err != nil {
		return ExemptionHost{}, err
	}
	out := exemptionHostFromRow(row, now)
	addrs, fail, err := s.resolveExemptionHost(ctx, row.ID, host, nil)
	switch {
	case err != nil:
		plog.From(ctx).Warn("防御豁免域名首次解析落库失败", zap.String("host", host), zap.Error(err))
	case fail != "":
		out.ResolveError = fail
	default:
		out.Addrs = addrs
		t := s.clock().UTC()
		out.ResolvedAt = &t
	}
	return out, nil
}

// deleteExemptionHost 删一条按域名的豁免并写审计；不存在返回 ok=false。
func (s *Service) deleteExemptionHost(ctx context.Context, id uuid.UUID, reason string) (bool, error) {
	row, ok, err := s.repo.DeleteExemptionHost(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	return true, s.audit.Write(ctx, auditsvc.Event{
		Action: ActionDefenseExemptionDelete, ResourceType: "node_defense_exemption_host", ResourceID: &id,
		Data: map[string]any{"hostname": row.Hostname, "addrs": row.Addrs(), "added_note": row.Note, "reason": reason},
	})
}

// resolveExemptionHost 解析一个域名并落库：成功（至少一个可用地址）整体替换地址集；失败把原因记在行上、保留旧地址，
// 原因经 fail 返回。err 只表示读写库出错。prev 是库里的旧地址，变了记一条日志。
func (s *Service) resolveExemptionHost(ctx context.Context, id uuid.UUID, host string, prev []netip.Addr) (addrs []netip.Addr, fail string, err error) {
	rctx, cancel := context.WithTimeout(ctx, exemptionHostResolveTimeout)
	raw, lerr := lookupExemptionHost(rctx, host)
	cancel()
	addrs = usableExemptionAddrs(raw)
	switch {
	case lerr != nil:
		fail = "解析失败：" + lerr.Error()
	case len(addrs) == 0:
		fail = "没有解析到公网地址"
	case len(addrs) > exemptionHostAddrsMax:
		fail = fmt.Sprintf("解析到 %d 个地址，超过 %d 个（像 CDN，不按它豁免）", len(addrs), exemptionHostAddrsMax)
	}
	if fail != "" {
		fail = clipErr(fail)
		return nil, fail, s.repo.SetExemptionHostError(ctx, id, fail)
	}
	txt := make([]string, len(addrs))
	for i, a := range addrs {
		txt[i] = a.String()
	}
	if err := s.repo.SetExemptionHostResolved(ctx, id, txt, s.clock().UTC()); err != nil {
		return nil, "", err
	}
	if prev != nil && !sameAddrs(prev, addrs) {
		plog.From(ctx).Info("防御豁免域名换了地址", zap.String("host", host), zap.Strings("addrs", txt))
	}
	return addrs, "", nil
}

// ExemptionHostResolveResult 是一轮域名解析的结果。
type ExemptionHostResolveResult struct{ Hosts, Changed, Failed int }

// ResolveExemptionHosts 解析全部有效的域名豁免（后台任务每 5 分钟一次）。单个域名失败不影响其他，记在行上。
func (s *Service) ResolveExemptionHosts(ctx context.Context) (ExemptionHostResolveResult, error) {
	var res ExemptionHostResolveResult
	now := s.clock().UTC()
	rows, err := s.repo.ListExemptionHosts(ctx)
	if err != nil {
		return res, err
	}
	for _, r := range rows {
		h := exemptionHostFromRow(r, now)
		if !h.Active {
			continue
		}
		res.Hosts++
		addrs, fail, err := s.resolveExemptionHost(ctx, h.ID, h.Hostname, h.Addrs)
		switch {
		case err != nil:
			return res, err
		case fail != "":
			res.Failed++
		case !sameAddrs(h.Addrs, addrs):
			res.Changed++
		}
	}
	return res, nil
}

// listExemptionHosts 读全部域名豁免（后台页用）。
func (s *Service) listExemptionHosts(ctx context.Context, now time.Time) ([]ExemptionHost, error) {
	rows, err := s.repo.ListExemptionHosts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ExemptionHost, 0, len(rows))
	for _, r := range rows {
		out = append(out, exemptionHostFromRow(r, now))
	}
	return out, nil
}

// clipErr 把错误原因截到 200 字以内（库里的列上限）。
func clipErr(s string) string {
	if utf8.RuneCountInString(s) <= 200 {
		return s
	}
	return string([]rune(s)[:199]) + "…"
}
