package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

// legacyBcryptDummyCost 是哑 bcrypt 的 cost：Xboard（PHP password_hash）的缺省值，迁入的哈希基本都是它。
const legacyBcryptDummyCost = 10

// bcryptCompare 是核对旧口令用的 bcrypt；测试换成计数的包装（同 argonDerive）。
var bcryptCompare = bcrypt.CompareHashAndPassword

// dummyBcryptHash 是哑 bcrypt 比对用的固定哈希，第一次用时现算（不把哈希串写进源码）。
var dummyBcryptHash = sync.OnceValue(func() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("pandora-dummy-legacy"), legacyBcryptDummyCost)
	if err != nil {
		panic(fmt.Sprintf("生成哑 bcrypt 哈希: %v", err)) // 只在 cost 越界时出错，常量不会
	}
	return h
})

// legacyBcryptInput 照 PHP 截到 bcrypt 只看的前 72 字节。
func legacyBcryptInput(password string) []byte {
	pw := []byte(password)
	if len(pw) > legacyBcryptMaxBytes {
		pw = pw[:legacyBcryptMaxBytes]
	}
	return pw
}

// dummyBcrypt 付一次与核对迁入旧口令相同的代价。登录的每条失败路径都各付一次 Argon2id 和一次 bcrypt（IAM-006）：
// 否则迁入账号（bcrypt 失败约 71ms）与不存在的邮箱（约 32ms）按耗时就能分开，切换后的 730 天里能把迁入账号枚举一遍。
// 调用方须持有名额。
func dummyBcrypt(password string) {
	_ = bcryptCompare(dummyBcryptHash(), legacyBcryptInput(password))
}

// verifyLegacyBcrypt 核对口令与 bcrypt 哈希；哈希本身坏了按不匹配处理并记警告。
func verifyLegacyBcrypt(ctx context.Context, password, hash string) bool {
	err := bcryptCompare([]byte(hash), legacyBcryptInput(password))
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
		dummyVerify(password) // 补上 Argon2id 那一份，与别的失败路径同价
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
