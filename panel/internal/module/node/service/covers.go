package service

// 订阅伪装域名（node_cover_hosts）的业务层：订阅里节点 server 写伪装域名，真实入口地址（IPv4、IPv6）只由
// 订阅链接下的私有 DoH 解析出来。伪装域名挂在入口地址上，同一地址的节点与中转线路共用一个。

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// coverHostRe 与库里 node_cover_hosts 的 CHECK 同一口径：小写字母数字与连字符的点分域名，至少两段。
var coverHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// CoverHost 是后台看到的一条伪装域名。
type CoverHost struct {
	Address   string
	CoverHost string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func coverFromModel(m model.NodeCoverHost) CoverHost {
	return CoverHost{Address: m.Address, CoverHost: m.CoverHost, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}
}

// coverAddrHostRe 与库里 node_cover_hosts 地址 CHECK 的域名分支同一口径：小写点分域名，至少两段，最后一段以字母开头
// （免得 1.2.3 这类残缺 IP 被当成域名）。
var coverAddrHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*\.[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// coverCheckAddress 收 IPv4、IPv6 字面量或域名（自家 DDNS）；返回规范写法。
// IP：DoH 对 A 回 IPv4、对 AAAA 回 IPv6，IPv4 映射的 IPv6 写法按 IPv4 收，带区域（%eth0）的不收。
// 域名：转小写；私有 DoH 回答时现解析（subscription 的 doh_resolve.go），节点 host 写同一个域名就能命中。
func coverCheckAddress(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	a, err := netip.ParseAddr(s)
	if err != nil {
		h := strings.ToLower(s)
		if len(h) <= 253 && coverAddrHostRe.MatchString(h) {
			return h, nil
		}
		return "", inventoryInvalid("address", "入口地址要写 IPv4、IPv6 地址或域名")
	}
	if a.Zone() != "" {
		return "", inventoryInvalid("address", "入口地址要写 IPv4、IPv6 地址或域名")
	}
	return a.Unmap().String(), nil
}

// coverCheckHost 校验伪装域名并转小写。
func coverCheckHost(raw string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(raw))
	if len(h) > 253 || !coverHostRe.MatchString(h) {
		return "", inventoryInvalid("cover_host", "伪装域名要写成 a.example.com 这样的域名")
	}
	return h, nil
}

func coverMapDBErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrCoverHostTaken):
		return errs.Newf(errs.Conflict, "这个伪装域名已用于同类（IPv4 或 IPv6）的别的地址")
	case errors.Is(err, repo.ErrCoverHostCheck):
		return errs.Newf(errs.ValidationFailed, "伪装域名数据不合法")
	}
	return err
}

// ListCoverHosts 列出全部伪装域名，按地址排序。
func (s *Service) ListCoverHosts(ctx context.Context) ([]CoverHost, error) {
	rows, err := s.repo.CoverHosts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]CoverHost, len(rows))
	for i, r := range rows {
		out[i] = coverFromModel(r)
	}
	return out, nil
}

// CoverHosts 返回「入口地址 → 伪装域名」，订阅拉取与私有 DoH 用（subscription 的 NodeSource）。
func (s *Service) CoverHosts(ctx context.Context) (map[string]string, error) {
	rows, err := s.repo.CoverHosts(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Address] = r.CoverHost
	}
	return out, nil
}

// PutCoverHost 给入口地址设伪装域名（已有则改），写审计。
func (s *Service) PutCoverHost(ctx context.Context, address, coverHost string) (CoverHost, error) {
	addr, err := coverCheckAddress(address)
	if err != nil {
		return CoverHost{}, err
	}
	host, err := coverCheckHost(coverHost)
	if err != nil {
		return CoverHost{}, err
	}
	var out model.NodeCoverHost
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		out, err = s.repo.PutCoverHost(ctx, addr, host)
		if err != nil {
			return coverMapDBErr(err)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.cover_host_put",
			ResourceType: "node_cover_host",
			Data:         map[string]any{"address": addr, "cover_host": host},
		})
	})
	if err != nil {
		return CoverHost{}, err
	}
	return coverFromModel(out), nil
}

// DeleteCoverHost 删入口地址的伪装域名，写审计；没有这条回 404。
func (s *Service) DeleteCoverHost(ctx context.Context, address string) error {
	addr, err := coverCheckAddress(address)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		ok, err := s.repo.DeleteCoverHost(ctx, addr)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "node.cover_host_delete",
			ResourceType: "node_cover_host",
			Data:         map[string]any{"address": addr},
		})
	})
}
