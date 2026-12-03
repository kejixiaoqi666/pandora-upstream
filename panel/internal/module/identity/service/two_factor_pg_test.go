package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// codeAt 用设置时给的密钥算 at 时刻的动态码（与验证器 App 同一算法）。
func codeAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	c, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// enableTwoFactorFor 给一个新账号开好两步验证，返回账号、密钥与恢复码；时钟钉在 now。
func enableTwoFactorFor(t *testing.T, e *env, ctx context.Context, now time.Time) (uuid.UUID, string, []string) {
	t.Helper()
	e.svc.now = func() time.Time { return now }
	u, err := e.svc.CreateUser(ctx, "tf-"+uuid.NewString()[:8]+"@example.test", "Passw0rd-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	uctx := asUser(ctx, u.ID)
	setup, err := e.svc.BeginTwoFactor(uctx)
	if err != nil {
		t.Fatal(err)
	}
	if setup.Secret == "" || !strings.HasPrefix(setup.QRPNG, "data:image/png;base64,") || !strings.HasPrefix(setup.URL, "otpauth://totp/") {
		t.Fatalf("设置返回不完整：%+v", setup)
	}
	codes, err := e.svc.EnableTwoFactor(uctx, codeAt(t, setup.Secret, now))
	if err != nil {
		t.Fatal(err)
	}
	return u.ID, setup.Secret, codes
}

func TestPGTwoFactorEnableAndVerify(t *testing.T) {
	e, ctx := newEnv(t)
	now := time.Date(2026, 11, 13, 8, 0, 10, 0, time.UTC)
	uid, secret, codes := enableTwoFactorFor(t, e, ctx, now)

	if len(codes) != recoveryCodeCount {
		t.Fatalf("恢复码 %d 个", len(codes))
	}
	// 开启时吊销其余会话、保留当前会话（asUser 的 s-cur），同用户端改密
	if c := e.revoker.calls; len(c) != 1 || c[0].user != uid || c[0].except != "s-cur" {
		t.Fatalf("开启两步验证应吊销其余会话并保留当前：%+v", c)
	}
	st, err := e.svc.MyTwoFactor(asUser(ctx, uid))
	if err != nil || !st.Enabled || st.RecoveryCodes != recoveryCodeCount {
		t.Fatalf("现状 %+v %v", st, err)
	}
	if on, _ := e.svc.TwoFactorEnabled(ctx, uid); !on {
		t.Fatal("开启后 TwoFactorEnabled 应为真")
	}
	if _, err := e.svc.BeginTwoFactor(asUser(ctx, uid)); errs.As(err).Code != errs.Conflict {
		t.Fatalf("已开启再生成应 409：%v", err)
	}

	// 开启用掉的那个时间片不能再用来登录（防重放）
	if _, err := e.svc.VerifySecondFactor(ctx, uid, codeAt(t, secret, now)); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("同一时间片的码用第二次应拒：%v", err)
	}
	// 下一个时间片的码能用一次，再用就拒
	later := now.Add(30 * time.Second)
	e.svc.now = func() time.Time { return later }
	next := codeAt(t, secret, later)
	if m, err := e.svc.VerifySecondFactor(ctx, uid, next[:3]+" "+next[3:]); err != nil || m != SecondFactorOTP {
		t.Fatalf("下一片的码（带空格）应通过：%q %v", m, err)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, next); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("重放应拒：%v", err)
	}
	// 容一个时间片的时钟差，再远就不认
	e.svc.now = func() time.Time { return later.Add(60 * time.Second) }
	if _, err := e.svc.VerifySecondFactor(ctx, uid, codeAt(t, secret, later.Add(90*time.Second))); err != nil {
		t.Fatalf("快一个时间片的码应通过：%v", err)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, codeAt(t, secret, later.Add(150*time.Second))); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("快三个时间片的码应拒：%v", err)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, "12345x"); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("格式不对应拒：%v", err)
	}

	// 恢复码只能用一次，大小写与分隔符不论
	rc := strings.ToUpper(codes[0])
	if m, err := e.svc.VerifySecondFactor(ctx, uid, rc); err != nil || m != SecondFactorRecovery {
		t.Fatalf("恢复码应通过：%q %v", m, err)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, codes[0]); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("恢复码用第二次应拒：%v", err)
	}
	if st, _ := e.svc.MyTwoFactor(asUser(ctx, uid)); st.RecoveryCodes != recoveryCodeCount-1 {
		t.Fatalf("剩余恢复码 %d", st.RecoveryCodes)
	}
	var used int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionTwoFactorRecoveryUsed, uid).Scan(&used); err != nil || used != 1 {
		t.Fatalf("恢复码审计 %d %v", used, err)
	}
}

func TestPGTwoFactorEnableRejectsWrongCode(t *testing.T) {
	e, ctx := newEnv(t)
	u, err := e.svc.CreateUser(ctx, "tf-wrong@example.test", "Passw0rd-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	uctx := asUser(ctx, u.ID)
	if _, err := e.svc.EnableTwoFactor(uctx, "123456"); errs.As(err).Code != errs.Conflict {
		t.Fatalf("没生成密钥就确认应 409：%v", err)
	}
	setup, err := e.svc.BeginTwoFactor(uctx)
	if err != nil {
		t.Fatal(err)
	}
	wrong := codeAt(t, setup.Secret, time.Now().Add(10*time.Minute))
	if _, err := e.svc.EnableTwoFactor(uctx, wrong); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("错码确认应拒：%v", err)
	}
	if on, _ := e.svc.TwoFactorEnabled(ctx, u.ID); on {
		t.Fatal("错码不该开启")
	}
	if len(e.revoker.calls) != 0 {
		t.Fatalf("没开启成功不该吊销会话：%+v", e.revoker.calls)
	}
	// 待开启时不算开着：登录照常一步
	if _, err := e.svc.VerifySecondFactor(ctx, u.ID, codeAt(t, setup.Secret, time.Now())); !errors.Is(err, ErrTwoFactorNotEnabled) {
		t.Fatalf("待开启时验码应回没开启：%v", err)
	}
}

func TestPGTwoFactorDisableAndAdminReset(t *testing.T) {
	e, ctx := newEnv(t)
	now := time.Date(2026, 11, 13, 9, 0, 5, 0, time.UTC)
	uid, secret, codes := enableTwoFactorFor(t, e, ctx, now)
	uctx := asUser(ctx, uid)
	later := now.Add(30 * time.Second)
	e.svc.now = func() time.Time { return later }

	err := e.svc.DisableTwoFactor(uctx, "wrong-password-1", codeAt(t, secret, later))
	if errs.As(err).Fields["password"] == "" {
		t.Fatalf("口令错应标到 password：%v", err)
	}
	if err := e.svc.DisableTwoFactor(uctx, "Passw0rd-long-enough", "000000"); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("码错应拒：%v", err)
	}
	if on, _ := e.svc.TwoFactorEnabled(ctx, uid); !on {
		t.Fatal("没关成不该关掉")
	}
	if err := e.svc.DisableTwoFactor(uctx, "Passw0rd-long-enough", codes[1]); err != nil {
		t.Fatalf("口令加恢复码应能关：%v", err)
	}
	if on, _ := e.svc.TwoFactorEnabled(ctx, uid); on {
		t.Fatal("关闭后应为假")
	}
	var left int
	if err := e.row(ctx, `SELECT count(*) FROM user_totp_recovery WHERE user_id = ?`, uid).Scan(&left); err != nil || left != 0 {
		t.Fatalf("关闭后恢复码应清空：%d %v", left, err)
	}

	// 后台替用户关闭：没开的 409，开着的关掉并写审计
	if err := e.svc.AdminResetTwoFactor(asAdmin(ctx, uuid.New()), uid, ""); !errors.Is(err, ErrTwoFactorNotEnabled) {
		t.Fatalf("没开时应 409：%v", err)
	}
	uid2, _, _ := enableTwoFactorFor(t, e, ctx, now)
	if err := e.svc.AdminResetTwoFactor(asAdmin(ctx, uuid.New()), uid2, "手机丢了"); err != nil {
		t.Fatal(err)
	}
	if on, _ := e.svc.TwoFactorEnabled(ctx, uid2); on {
		t.Fatal("后台关闭后应为假")
	}
	var reason string
	if err := e.row(ctx, `SELECT data->>'reason' FROM audit_events WHERE action = ? AND resource_id = ?`, ActionTwoFactorReset, uid2).Scan(&reason); err != nil || reason != "手机丢了" {
		t.Fatalf("后台关闭审计 %q %v", reason, err)
	}
}

// 密钥按账号封存：把别人的密文挪过来解不开，验码失败而不是认成别人的码。
func TestPGTwoFactorSecretBoundToUser(t *testing.T) {
	e, ctx := newEnv(t)
	now := time.Date(2026, 11, 13, 10, 0, 5, 0, time.UTC)
	a, secretA, _ := enableTwoFactorFor(t, e, ctx, now)
	b, _, _ := enableTwoFactorFor(t, e, ctx, now)
	if err := e.exec(ctx, `UPDATE user_totp SET secret_enc = (SELECT secret_enc FROM user_totp WHERE user_id = ?) WHERE user_id = ?`, a, b); err != nil {
		t.Fatal(err)
	}
	later := now.Add(30 * time.Second)
	e.svc.now = func() time.Time { return later }
	if _, err := e.svc.VerifySecondFactor(ctx, b, codeAt(t, secretA, later)); err == nil {
		t.Fatal("挪来的密文不该能验过")
	}
}

// 重新生成恢复码：要口令和一个码；旧的（用过的、没用过的）全部作废、新的能用，不吊销会话，审计记作废前剩几个。
func TestPGTwoFactorRegenerateRecoveryCodes(t *testing.T) {
	e, ctx := newEnv(t)
	now := time.Date(2026, 11, 13, 10, 0, 5, 0, time.UTC)
	uid, secret, old := enableTwoFactorFor(t, e, ctx, now)
	uctx := asUser(ctx, uid)
	if _, err := e.svc.VerifySecondFactor(ctx, uid, old[0]); err != nil { // 先用掉一个，剩 9 个
		t.Fatal(err)
	}
	revokesBefore := len(e.revoker.calls)
	later := now.Add(30 * time.Second)
	e.svc.now = func() time.Time { return later }

	if _, err := e.svc.RegenerateRecoveryCodes(uctx, "wrong-password-1", codeAt(t, secret, later)); errs.As(err).Fields["password"] == "" {
		t.Fatalf("口令错应标到 password：%v", err)
	}
	if _, err := e.svc.RegenerateRecoveryCodes(uctx, "Passw0rd-long-enough", "000000"); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("码错应拒：%v", err)
	}
	if st, _ := e.svc.MyTwoFactor(uctx); st.RecoveryCodes != recoveryCodeCount-1 {
		t.Fatalf("没换成不该动恢复码：剩 %d", st.RecoveryCodes)
	}

	fresh, err := e.svc.RegenerateRecoveryCodes(uctx, "Passw0rd-long-enough", codeAt(t, secret, later))
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh) != recoveryCodeCount {
		t.Fatalf("新恢复码 %d 个", len(fresh))
	}
	if st, _ := e.svc.MyTwoFactor(uctx); !st.Enabled || st.RecoveryCodes != recoveryCodeCount {
		t.Fatalf("换完应开着且剩 %d 个：%+v", recoveryCodeCount, st)
	}
	if len(e.revoker.calls) != revokesBefore {
		t.Fatalf("重新生成恢复码不该吊销会话：%+v", e.revoker.calls)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, old[1]); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("旧的恢复码应作废：%v", err)
	}
	if m, err := e.svc.VerifySecondFactor(ctx, uid, fresh[0]); err != nil || m != SecondFactorRecovery {
		t.Fatalf("新的恢复码应能用：%q %v", m, err)
	}
	var leftBefore string
	if err := e.row(ctx, `SELECT data->>'left_before' FROM audit_events WHERE action = ? AND resource_id = ?`,
		ActionTwoFactorRecoveryRegenerated, uid).Scan(&leftBefore); err != nil || leftBefore != "9" {
		t.Fatalf("审计应记作废前剩 9 个：%q %v", leftBefore, err)
	}

	// 用一个恢复码也能换（同关闭）；换的那一个在验码时就作废，不算进新的
	later2 := later.Add(30 * time.Second)
	e.svc.now = func() time.Time { return later2 }
	again, err := e.svc.RegenerateRecoveryCodes(uctx, "Passw0rd-long-enough", fresh[1])
	if err != nil || len(again) != recoveryCodeCount {
		t.Fatalf("用恢复码换：%d %v", len(again), err)
	}
	if _, err := e.svc.VerifySecondFactor(ctx, uid, fresh[2]); !errors.Is(err, ErrSecondFactorInvalid) {
		t.Fatalf("上一批应作废：%v", err)
	}
}

// 没开两步验证的账号不能重新生成。
func TestPGTwoFactorRegenerateNeedsEnabled(t *testing.T) {
	e, ctx := newEnv(t)
	u, err := e.svc.CreateUser(ctx, "tf-regen-off@example.test", "Passw0rd-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RegenerateRecoveryCodes(asUser(ctx, u.ID), "Passw0rd-long-enough", "123456"); !errors.Is(err, ErrTwoFactorNotEnabled) {
		t.Fatalf("没开时应 409：%v", err)
	}
}
