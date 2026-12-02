package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"

	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 迁入账号的旧口令（迁移专用，限期）：从 Xboard 迁来的用户口令是 bcrypt。登录时账号没有 Argon2id 口令、但有旧哈希，
// 就用 bcrypt 验；验过立刻换成 Argon2id（写 user_passwords 的触发器同时删掉旧哈希）。旧哈希由保留期任务在
// LegacyPasswordRetentionDays 天后清掉，那之后没登录过的账号走找回密码。

// LegacyPasswordRetentionDays 是旧口令哈希的保留天数。
const LegacyPasswordRetentionDays = 730

// legacyBcryptMaxBytes 是 bcrypt 只看的口令字节数：PHP 的 password_hash 超出部分静默截断，Go 的实现会报错，这里照 PHP 截。
const legacyBcryptMaxBytes = 72

// verifyLegacyBcrypt 核对口令与 bcrypt 哈希；哈希本身坏了按不匹配处理并记警告。
func verifyLegacyBcrypt(ctx context.Context, password, hash string) bool {
	pw := []byte(password)
	if len(pw) > legacyBcryptMaxBytes {
		pw = pw[:legacyBcryptMaxBytes]
	}
	err := bcrypt.CompareHashAndPassword([]byte(hash), pw)
	if err == nil {
		return true
	}
	if !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		plog.From(ctx).Warn("旧口令哈希无法解析", zap.Error(err))
	}
	return false
}

// authenticateLegacy 处理「没有 Argon2id 口令、但有迁入的旧口令」的账号。handled 为 false 表示没有旧口令，
// 调用方照原路径处理（仍持有名额）；handled 为 true 时本函数已归还名额，结果就是登录结果。
func (s *Service) authenticateLegacy(ctx context.Context, cred repo.Credential, password string, release func()) (u User, handled bool, err error) {
	algo, hash, ok, qerr := s.repo.LegacyPassword(ctx, cred.ID)
	if qerr != nil {
		release()
		return User{}, true, errs.Wrap(errs.Internal, qerr)
	}
	if !ok || algo != "bcrypt" {
		return User{}, false, nil
	}
	if !verifyLegacyBcrypt(ctx, password, hash) {
		release()
		return toUser(cred.User), true, ErrInvalidCredentials
	}
	if cred.Status != StatusActive {
		release()
		return toUser(cred.User), true, ErrAccountInactive
	}
	phc, herr := hashPHC(password)
	release()
	if herr != nil {
		return User{}, true, errs.Wrap(errs.Internal, fmt.Errorf("旧口令换 Argon2id: %w", herr))
	}
	if uerr := s.repo.UpsertPassword(ctx, cred.ID, phc); uerr != nil {
		// 换失败不挡登录：旧哈希还在，下次登录再换
		plog.From(ctx).Warn("旧口令换 Argon2id 失败", zap.Error(uerr))
	}
	return toUser(cred.User), true, nil
}

// PurgeLegacyPasswords 删 before 之前导入的旧口令哈希，最多 batch 行（保留期任务用）。
func (s *Service) PurgeLegacyPasswords(ctx context.Context, before time.Time, batch int) (int, error) {
	if batch < 1 || batch > 10000 {
		return 0, fmt.Errorf("identity: purge batch 须在 1 到 10000 之间")
	}
	return s.repo.PurgeLegacyPasswords(ctx, before, batch)
}
