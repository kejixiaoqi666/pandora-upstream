package service

// 「自己的机器」标记（00153，2026-11-13 用户「不算豁免做一个标记，因为可以避免是别人用我们机器干坏事」）：
// 管理员在误判回放里把认证成功的机房来源标成自家的中转、出口。标记**不是豁免**：
//   - 不进 FilterDenyPrefixes 的豁免集合，封国内机房照样会封它；
//   - 别人借我们的机器作恶照样封；
//   - 只表示「有人看过、知道是谁」：误判回放里单独显示，不算「还没登记」，不再推高启用风险等级（defense_risk.go）。

import (
	"context"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// ActionDefenseOwnCreate、ActionDefenseOwnDelete 是标记增删的审计动作（前端 ACTION_NAMES 要有同名项）。
	ActionDefenseOwnCreate = "node.defense_own.create"
	ActionDefenseOwnDelete = "node.defense_own.delete"
	// DefenseOwnMax 是标记条数上限（防名单失控，同人工豁免）。
	DefenseOwnMax = 500
)

// OwnSource 是一条「自己的机器」标记。
type OwnSource struct {
	ID        uuid.UUID
	Prefix    netip.Prefix
	Note      string
	CreatedAt time.Time
}

func ownFromRow(r repo.OwnSourceRow) (OwnSource, bool) {
	p, err := netip.ParsePrefix(r.Prefix)
	if err != nil {
		return OwnSource{}, false
	}
	return OwnSource{ID: r.ID, Prefix: p, Note: r.Note, CreatedAt: r.CreatedAt.UTC()}, true
}

// listOwnSources 读全部标记。
func (s *Service) listOwnSources(ctx context.Context) ([]OwnSource, error) {
	rows, err := s.repo.ListOwnSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]OwnSource, 0, len(rows))
	for _, r := range rows {
		if o, ok := ownFromRow(r); ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// ownMatch 返回与前缀重叠的第一条标记。
func ownMatch(own []OwnSource, p netip.Prefix) (OwnSource, bool) {
	for _, o := range own {
		if o.Prefix.Overlaps(p) {
			return o, true
		}
	}
	return OwnSource{}, false
}

// OwnAddrs 从一批地址里挑出自家的：`servers` 表里的公网地址（经 node 的 DefenseInfraAddrs）或标成「自己的机器」的网段。
// 结果的键是传进来的地址原样，只含自家的那些。自家网段与服务器地址各读一次，再在内存里比，批多大都是两趟读库。
func (s *Service) OwnAddrs(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]bool, error) {
	out := map[netip.Addr]bool{}
	if len(addrs) == 0 {
		return out, nil
	}
	own, err := s.listOwnSources(ctx)
	if err != nil {
		return nil, err
	}
	var infra []netip.Prefix
	if s.nodes != nil {
		raw, err := s.nodes.DefenseInfraAddrs(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range raw {
			if ip, perr := netip.ParseAddr(a); perr == nil {
				infra = append(infra, sourcePrefix(ip.Unmap()))
			}
		}
	}
	for _, addr := range addrs {
		p := sourcePrefix(addr.Unmap())
		if _, ok := ownMatch(own, p); ok {
			out[addr] = true
			continue
		}
		for _, ip := range infra {
			if ip.Overlaps(p) {
				out[addr] = true
				break
			}
		}
	}
	return out, nil
}

// loadOwnIPSet 把自有服务器公网地址与手动标记的「自己的机器」前缀装配进不可变 ipSet，供实时判定热路径与批作业使用。
// exact 只放能确定是某一台自家机器的单个地址：服务器的实际地址（不扩成 IPv6 /64，DDNS 解析不出来时不用库里的旧 IP）
// 与单地址的标记，按网段拉黑时只豁免它们（xiaobai 12-19 定）；网段标记里可能有别人的机器，不进 exact。
func (s *Service) loadOwnIPSet(ctx context.Context) (*ipSet, *ipSet, error) {
	set, exact := newIPSet(), newIPSet()
	if s.repo != nil {
		own, err := s.listOwnSources(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, o := range own {
			set.add(o.Prefix.String())
			if o.Prefix.IsSingleIP() {
				exact.add(o.Prefix.Addr().String())
			}
		}
	}
	if s.nodes != nil {
		raw, err := s.nodes.DefenseInfraAddrs(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range raw {
			if ip, perr := netip.ParseAddr(a); perr == nil {
				set.add(sourcePrefix(ip.Unmap()).String())
			}
		}
		raw, err = s.nodes.DefenseInfraExactAddrs(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range raw {
			if ip, perr := netip.ParseAddr(a); perr == nil {
				exact.add(ip.Unmap().WithZone("").String())
			}
		}
	}
	set.seal()
	exact.seal()
	return set, exact, nil
}

// IsOwnAddr 报告一个地址是不是自家的（口径同 OwnAddrs）。
// 溯源页「加入名单」用它拦住对自家地址的手动拦截；只读，统计不受影响。
func (s *Service) IsOwnAddr(ctx context.Context, addr netip.Addr) (bool, error) {
	own, err := s.OwnAddrs(ctx, []netip.Addr{addr})
	if err != nil {
		return false, err
	}
	return own[addr], nil
}

// CreateOwnSource 把一个网段标成自己的机器：校验（同人工豁免：只收公网、IPv4 不比 /16 宽、IPv6 不比 /48 宽）、去重、限条数、写审计。
func (s *Service) CreateOwnSource(ctx context.Context, prefix, note string) (OwnSource, error) {
	fields := map[string]string{}
	p, msg := parseExemptionPrefix(prefix)
	if msg != "" {
		// 宽窄、公网的规则同豁免，文案改成标记的说法（假后端 defense-exempt.ts 的 ownPrefixMsg 同口径）
		fields["prefix"] = strings.ReplaceAll(strings.ReplaceAll(msg, "，豁免范围太大等于关掉策略", ""), "豁免", "标记")
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > DefenseExemptionNoteMax {
		fields["note"] = "备注最多 200 字"
	}
	if len(fields) > 0 {
		return OwnSource{}, errs.Invalid(fields)
	}
	var by *uuid.UUID
	if pr, ok := authn.From(ctx); ok {
		id := pr.UserID
		by = &id
	}
	row := repo.OwnSourceRow{ID: uuid.New(), Prefix: p.String(), Note: note, CreatedBy: by, CreatedAt: s.clock().UTC().Truncate(time.Microsecond)}
	var out OwnSource
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.repo.ListOwnSources(ctx)
		if err != nil {
			return err
		}
		if len(rows) >= DefenseOwnMax {
			return errs.Newf(errs.Conflict, "「自己的机器」标记已达上限，请先清理不用的")
		}
		ok, err := s.repo.InsertOwnSource(ctx, row)
		if err != nil {
			return err
		}
		if !ok {
			return errs.Invalid(map[string]string{"prefix": "这个网段已经标记过了"})
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseOwnCreate, ResourceType: "node_defense_own_source", ResourceID: &row.ID,
			Data: map[string]any{"prefix": row.Prefix, "reason": note},
		}); err != nil {
			return err
		}
		out, _ = ownFromRow(row)
		return nil
	})
	if err != nil {
		return OwnSource{}, err
	}
	s.publishQuietly(ctx)
	return out, nil
}

// DeleteOwnSource 取消一条标记并写审计；不存在回 404。note 是原因，选填。
func (s *Service) DeleteOwnSource(ctx context.Context, id uuid.UUID, note string) error {
	reason, err := requireDefenseReason("取消标记", note)
	if err != nil {
		return err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.DeleteOwnSource(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseOwnDelete, ResourceType: "node_defense_own_source", ResourceID: &id,
			Data: map[string]any{"prefix": row.Prefix, "added_note": row.Note, "reason": reason},
		})
	})
	if err != nil {
		return err
	}
	s.publishQuietly(ctx)
	return nil
}
