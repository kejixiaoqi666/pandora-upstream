package service

// 分销礼品卡的管理密码（12-13 定：客户免注册，兑换时设一个管理密码，之后凭管理编号与它查询、换链接）。
// 与账号口令同一套 Argon2id 参数、同一道用户端并发闸、同一条口令策略；卡归 reseller 模块，这里只算与核对哈希。

import (
	"context"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// HashHolderSecret 校验并算管理密码的 PHC 串。在事务外调；排不上并发闸回 503。
func (s *Service) HashHolderSecret(ctx context.Context, secret string) (string, error) {
	if err := validatePassword(secret, false); err != nil {
		return "", err
	}
	release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
	if err != nil {
		return "", err
	}
	defer release()
	phc, err := hashPHC(secret)
	if err != nil {
		return "", errs.Wrap(errs.Internal, err)
	}
	return phc, nil
}

// VerifyHolderSecret 核对管理密码。phc 为空（管理编号对不上）时照样付一次 Argon2id，耗时与核对失败相同。
func (s *Service) VerifyHolderSecret(ctx context.Context, phc, secret string) (bool, error) {
	release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
	if err != nil {
		return false, err
	}
	defer release()
	if phc == "" {
		dummyVerify(secret)
		return false, nil
	}
	ok, _, err := verifyPHC(secret, phc)
	if err != nil {
		return false, errs.Wrap(errs.Internal, err)
	}
	return ok, nil
}
