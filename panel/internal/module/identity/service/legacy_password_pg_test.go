package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/aegispanel/aegis/internal/pkg/authn"
)

func legacyCount(t *testing.T, e *env, ctx context.Context, table string, id any) int {
	t.Helper()
	var n int
	if err := e.row(ctx, "SELECT count(*) FROM "+table+" WHERE user_id = $1", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// seedLegacyBcrypt 照迁入时的样子给账号写一条 bcrypt 旧口令（迁入工具已删，线上还有这样的账号）。
func seedLegacyBcrypt(e *env, ctx context.Context, userID any, hash string, at time.Time) error {
	return e.exec(ctx, "INSERT INTO user_legacy_passwords (user_id, algo, hash, imported_at) VALUES ($1, 'bcrypt', $2, $3)", userID, hash, at)
}

// 迁入账号只有 bcrypt 旧口令：错口令进不去；对口令登录后换成 Argon2id、旧哈希被删，下次走 Argon2id。
func TestLegacyBcryptLoginUpgradesToArgon2id(t *testing.T) {
	e, ctx := newEnv(t)
	u := e.mkUser(t, ctx, "legacy-login@example.test", "Passw0rdLong1")
	if err := e.exec(ctx, "DELETE FROM user_passwords WHERE user_id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	// PHP 的 $2y$ 与 Go 的 $2a$ 同一算法：用 $2y$ 前缀验证兼容
	raw, err := bcrypt.GenerateFromPassword([]byte("OldPass123"), 4)
	if err != nil {
		t.Fatal(err)
	}
	hash := "$2y$" + strings.TrimPrefix(string(raw), "$2a$")
	if err := seedLegacyBcrypt(e, ctx, u.ID, hash, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, u.Email, "WrongPass123"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("错口令应拒绝：%v", err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u.ID) != 1 || legacyCount(t, e, ctx, "user_passwords", u.ID) != 0 {
		t.Fatal("错口令不该动旧哈希，也不该写 Argon2id")
	}
	got, err := e.svc.Authenticate(ctx, authn.AudiencePublic, u.Email, "OldPass123")
	if err != nil || got.ID != u.ID {
		t.Fatalf("旧口令应能登录：%+v %v", got, err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u.ID) != 0 || legacyCount(t, e, ctx, "user_passwords", u.ID) != 1 {
		t.Fatal("登录后旧哈希该删、Argon2id 该写")
	}
	if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, u.Email, "OldPass123"); err != nil {
		t.Fatalf("换成 Argon2id 后同一口令仍能登录：%v", err)
	}
}

// 旧口令账号被停用：口令对也回停用，且不换哈希。
func TestLegacyBcryptInactiveAccountNotUpgraded(t *testing.T) {
	e, ctx := newEnv(t)
	u := e.mkUser(t, ctx, "legacy-inactive@example.test", "Passw0rdLong1")
	if err := e.exec(ctx, "DELETE FROM user_passwords WHERE user_id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	raw, _ := bcrypt.GenerateFromPassword([]byte("OldPass123"), 4)
	if err := seedLegacyBcrypt(e, ctx, u.ID, string(raw), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, "UPDATE users SET status = 'suspended' WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, u.Email, "OldPass123"); !errors.Is(err, ErrAccountInactive) {
		t.Fatalf("停用账号：%v", err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u.ID) != 1 {
		t.Fatal("停用账号不该换哈希")
	}
}

// 写 user_passwords 的任何动作（重置、修改）都带走旧哈希：旧口令改密后不能再用；超期的旧哈希由清理删掉。
func TestLegacyBcryptClearedByPasswordWriteAndPurge(t *testing.T) {
	e, ctx := newEnv(t)
	u := e.mkUser(t, ctx, "legacy-clear@example.test", "Passw0rdLong1")
	raw, _ := bcrypt.GenerateFromPassword([]byte("OldPass123"), 4)
	if err := seedLegacyBcrypt(e, ctx, u.ID, string(raw), time.Now()); err != nil {
		t.Fatal(err)
	}
	// 账号已有 Argon2id 口令：这一步模拟「改密」写 user_passwords
	if err := e.exec(ctx, "UPDATE user_passwords SET rotated_at = now() WHERE user_id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u.ID) != 0 {
		t.Fatal("写 user_passwords 后旧哈希该被触发器删掉")
	}

	u2 := e.mkUser(t, ctx, "legacy-purge@example.test", "Passw0rdLong1")
	if err := e.exec(ctx, "DELETE FROM user_passwords WHERE user_id = $1", u2.ID); err != nil {
		t.Fatal(err)
	}
	if err := seedLegacyBcrypt(e, ctx, u2.ID, string(raw), time.Now().AddDate(0, 0, -(LegacyPasswordRetentionDays+1))); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.PurgeLegacyPasswords(ctx, time.Now().AddDate(0, 0, -LegacyPasswordRetentionDays), 100)
	if err != nil || n < 1 {
		t.Fatalf("清理：%d %v", n, err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u2.ID) != 0 {
		t.Fatal("超期旧哈希该被清掉")
	}
}

// 迁入后没登录过的账号（只有旧哈希、没有 user_passwords 行）注销时，旧哈希同样删掉：触发器只挂在 user_passwords 上，碰不到它。
func TestLegacyBcryptClearedByDeleteUser(t *testing.T) {
	e, ctx := newEnv(t)
	e.svc.UseAccountCloser(&fakeCloser{})
	e.svc.UseOrderCanceller(&fakeCanceller{})
	e.svc.UseCommissionVoider(&fakeVoider{})
	e.svc.UseTelegramUnbinder(&fakeUnbinder{})
	admin := e.mkUser(t, ctx, "legacy-del-adm@example.test", "Passw0rdLong1")
	u := e.mkUser(t, ctx, "legacy-del@example.test", "Passw0rdLong1")
	if err := e.exec(ctx, "DELETE FROM user_passwords WHERE user_id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	raw, _ := bcrypt.GenerateFromPassword([]byte("OldPass123"), 4)
	if err := seedLegacyBcrypt(e, ctx, u.ID, string(raw), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteUser(asAdmin(ctx, admin.ID), u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if legacyCount(t, e, ctx, "user_legacy_passwords", u.ID) != 0 {
		t.Fatal("注销后旧口令哈希还在")
	}
}

// 登录的每条失败路径都各付一次 Argon2id 和一次 bcrypt（IAM-006）：不存在的邮箱、没有口令的账号、Argon2id 口令错、
// 迁入账号 bcrypt 口令错。按调用次数断言，不按耗时（耗时随机器变）。少了任何一份，迁入账号就能按耗时分辨出来。
func TestAuthenticateFailurePathsPayBothHashes(t *testing.T) {
	e, ctx := newEnv(t)
	argonUser := e.mkUser(t, ctx, "cost-argon@example.test", "Passw0rdLong1")
	noPass := e.mkUser(t, ctx, "cost-nopass@example.test", "Passw0rdLong1")
	legacy := e.mkUser(t, ctx, "cost-legacy@example.test", "Passw0rdLong1")
	for _, id := range []any{noPass.ID, legacy.ID} {
		if err := e.exec(ctx, "DELETE FROM user_passwords WHERE user_id = $1", id); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := bcrypt.GenerateFromPassword([]byte("OldPass123"), 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedLegacyBcrypt(e, ctx, legacy.ID, string(raw), time.Now()); err != nil {
		t.Fatal(err)
	}

	var argonN, bcryptN int
	origArgon, origBcrypt := argonDerive, bcryptCompare
	t.Cleanup(func() { argonDerive, bcryptCompare = origArgon, origBcrypt })
	argonDerive = func(password, salt []byte, iter, memory uint32, threads uint8, keyLen uint32) []byte {
		argonN++
		return origArgon(password, salt, iter, memory, threads, keyLen)
	}
	bcryptCompare = func(hash, password []byte) error {
		bcryptN++
		return origBcrypt(hash, password)
	}

	cases := []struct{ name, email string }{
		{"不存在的邮箱", "cost-ghost@example.test"},
		{"没有口令的账号", noPass.Email},
		{"Argon2id 口令错", argonUser.Email},
		{"迁入账号口令错", legacy.Email},
	}
	for _, c := range cases {
		argonN, bcryptN = 0, 0
		if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, c.email, "WrongPass999"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("%s：应回 ErrInvalidCredentials：%v", c.name, err)
		}
		if argonN != 1 || bcryptN != 1 {
			t.Fatalf("%s：Argon2id %d 次、bcrypt %d 次，应各 1 次", c.name, argonN, bcryptN)
		}
	}
}
