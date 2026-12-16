package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"

	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

type ShopDomain struct {
	Host, Status, TXTName, TXTValue, Target, RedeemURL string
}

func (s *Service) shopAllowed(ctx context.Context, host string) (bool, error) {
	hosts, err := s.platformHosts(ctx)
	if err != nil {
		return false, err
	}
	for h := range domainrole.Set(hosts...) {
		// 不允许父域和子域，避免共享 Cookie 或接管平台的子域。
		if host == h || strings.HasSuffix(host, "."+h) || strings.HasSuffix(h, "."+host) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Service) liveShop(ctx context.Context, owner uuid.UUID, host string) (repo.Shop, error) {
	row, err := s.repo.LiveShop(ctx, owner, host)
	if err != nil || row.Host == "" {
		return repo.Shop{}, err
	}
	ok, err := s.shopAllowed(ctx, row.Host)
	if errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return repo.Shop{}, nil
	}
	if !ok {
		return repo.Shop{}, err
	}
	return row, nil
}

type ShopBinding struct {
	Owner, Challenge uuid.UUID
	Host             string
}

func (s *Service) ShopHost(ctx context.Context, host string) (ShopBinding, error) {
	row, err := s.liveShop(ctx, uuid.Nil, strings.ToLower(host))
	return ShopBinding{Owner: row.Owner, Host: row.Host, Challenge: row.Challenge}, err
}

func (s *Service) ShopRedeemURL(ctx context.Context, owner uuid.UUID) (string, error) {
	row, err := s.liveShop(ctx, owner, "")
	if err != nil || row.Host == "" {
		return "", err
	}
	return "https://" + row.Host + "/redeem", nil
}

func (s *Service) ShopDomain(ctx context.Context) (ShopDomain, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return ShopDomain{}, err
	}
	row, err := s.repo.Shop(ctx, p.UserID)
	if err != nil {
		return ShopDomain{}, err
	}
	base, err := s.subs.ResellerRedeemURL(ctx)
	if err != nil && !errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return ShopDomain{}, err
	}
	out := shopView(row, base)
	if row.Status == "active" {
		url, err := s.ShopRedeemURL(ctx, p.UserID)
		if err != nil && !errors.Is(err, subsvc.ErrResellerDomainMissing) {
			return ShopDomain{}, err
		}
		if url == "https://"+row.Host+"/redeem" && out.Target != "" {
			out.RedeemURL = url
		} else {
			out.Status = "failed"
		}
	}
	return out, nil
}

func shopView(row repo.Shop, base string) ShopDomain {
	v := ShopDomain{Status: "none", Target: domainrole.HostOf(base), RedeemURL: base}
	if row.Host != "" {
		v.Host, v.Status = row.Host, row.Status
		v.TXTName = "_pandora." + row.Host
		v.TXTValue = "pandora=" + row.Challenge.String()
	}
	return v
}

func (s *Service) PrepareShop(ctx context.Context, raw string) (ShopDomain, error) {
	if _, _, err := s.requireActive(ctx); err != nil {
		return ShopDomain{}, err
	}
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, ":/?#@\\") {
		return ShopDomain{}, errs.Invalid(map[string]string{"host": "请填写完整域名，不含协议、端口和路径"})
	}
	host, err := idna.Lookup.ToASCII(raw)
	if err != nil {
		return ShopDomain{}, errs.Invalid(map[string]string{"host": "域名格式不正确，请检查字符和短横线的位置"})
	}
	base, err := subsvc.NormalizeBaseURL("https://" + host)
	if len(host) > 240 || slices.ContainsFunc(strings.Split(host, "."), func(label string) bool { return len(label) > 63 }) {
		return ShopDomain{}, errs.Invalid(map[string]string{"host": "域名转换后过长，请缩短域名"})
	}
	if err != nil || base != "https://"+host {
		return ShopDomain{}, errs.Invalid(map[string]string{"host": "请填写完整域名，例如 redeem.example.com"})
	}
	ok, err := s.shopAllowed(ctx, host)
	if err != nil {
		return ShopDomain{}, err
	}
	if !ok {
		return ShopDomain{}, errs.Invalid(map[string]string{"host": "不能使用平台域名"})
	}
	if _, err = s.subs.ResellerRedeemURL(ctx); err != nil {
		return ShopDomain{}, err
	}
	return s.changeShop(ctx, host)
}

func (s *Service) DeleteShop(ctx context.Context) (ShopDomain, error) { return s.changeShop(ctx, "") }

func (s *Service) changeShop(ctx context.Context, host string) (ShopDomain, error) {
	p, err := principal(ctx)
	if err != nil {
		return ShopDomain{}, err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.lockActive(ctx, p.UserID); err != nil {
			return err
		}
		changed, err := s.repo.SetShop(ctx, p.UserID, host)
		if err != nil || !changed {
			return err
		}
		return s.writeAudit(ctx, "reseller.shop_changed", resourceUser, p.UserID, map[string]any{"host": host})
	})
	if err != nil {
		return ShopDomain{}, err
	}
	return s.ShopDomain(ctx)
}

func (s *Service) VerifyShop(ctx context.Context) (ShopDomain, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return ShopDomain{}, err
	}
	row, err := s.repo.Shop(ctx, p.UserID)
	if err != nil {
		return ShopDomain{}, err
	}
	if row.Host == "" {
		return ShopDomain{}, errs.Newf(errs.Conflict, "请先填写域名")
	}
	if err = s.checkShop(ctx, row, true); err != nil {
		return ShopDomain{}, err
	}
	return s.ShopDomain(ctx)
}

func (s *Service) checkShop(ctx context.Context, row repo.Shop, manual bool) error {
	base, err := s.subs.ResellerRedeemURL(ctx)
	if err != nil && !errors.Is(err, subsvc.ErrResellerDomainMissing) {
		return err
	}
	allowed := false
	if base != "" {
		allowed, err = s.shopAllowed(ctx, row.Host)
		if err != nil {
			return err
		}
	}
	status := "failed"
	var until *time.Time
	if allowed {
		dns, expiry := s.probeShop(ctx, shopView(row, base))
		if dns {
			status = "issuing"
			if expiry.After(s.clock()) {
				status = "active"
				lease := s.clock().Add(10 * time.Minute)
				if expiry.Before(lease) {
					lease = expiry
				}
				until = &lease
			}
		}
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if manual {
			if _, err := s.lockActive(ctx, row.Owner); err != nil {
				return err
			}
		}
		changed, err := s.repo.CheckedShop(ctx, row, status, until)
		if errors.Is(err, repo.ErrShopClaim) {
			return errs.Newf(errs.Conflict, "域名已被绑定")
		}
		if err != nil {
			return err
		}
		if !changed && manual {
			return errs.Newf(errs.Conflict, "域名状态已变化，请刷新")
		}
		if !changed || row.Status == status {
			return nil
		}
		return s.writeAudit(ctx, "reseller.shop_checked", resourceUser, row.Owner, map[string]any{"host": row.Host, "status": status})
	})
}

func (s *Service) RefreshShops(ctx context.Context) error {
	rows, err := s.repo.DueShops(ctx)
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(12)
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error { return s.checkShop(ctx, row, false) })
	}
	return errors.Join(group.Wait(), ctx.Err())
}
