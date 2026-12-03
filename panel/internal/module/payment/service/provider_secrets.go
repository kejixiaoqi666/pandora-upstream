package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/google/uuid"
)

// SecretInfo 是后台看一项渠道密钥的样子：末 4 位与最近一次修改，没有明文。
// Last4 在密钥不足 8 个字符时为空；UpdatedAt / UpdatedBy 在这项记录加上之前存的密钥上为 nil。
type SecretInfo struct {
	Last4          string
	UpdatedAt      *time.Time
	UpdatedBy      *uuid.UUID
	UpdatedByEmail string
}

func secretInfo(plain string, at *time.Time, by *uuid.UUID) *SecretInfo {
	if plain == "" {
		return nil
	}
	return &SecretInfo{Last4: crypto.SecretTail(plain), UpdatedAt: at, UpdatedBy: by}
}

// stampChanged 给相对 before 改过的密钥记上修改时间与修改人（ctx 里的登录主体；没有时只记时间）。
func stampChanged(ctx context.Context, c *credentials, before credentials, now time.Time) {
	var by *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		by = &id
	}
	if c.Key != before.Key {
		c.KeyChangedAt, c.KeyChangedBy = &now, by
	}
	if c.WebhookSecret != before.WebhookSecret {
		c.WebhookSecretChangedAt, c.WebhookSecretChangedBy = &now, by
	}
}

// fillSecretEditors 一次查出各渠道密钥修改人的邮箱；查不到的（账号已删）留空。
func (s *Service) fillSecretEditors(ctx context.Context, views []ProviderView) error {
	var ids []uuid.UUID
	for _, v := range views {
		for _, si := range []*SecretInfo{v.Key, v.WebhookSecret} {
			if si != nil && si.UpdatedBy != nil {
				ids = append(ids, *si.UpdatedBy)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	emails, err := s.identity.Emails(ctx, ids)
	if err != nil {
		return err
	}
	for _, v := range views {
		for _, si := range []*SecretInfo{v.Key, v.WebhookSecret} {
			if si != nil && si.UpdatedBy != nil {
				si.UpdatedByEmail = emails[*si.UpdatedBy]
			}
		}
	}
	return nil
}
