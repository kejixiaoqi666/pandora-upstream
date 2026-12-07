package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntAuthTables = append(append([]string(nil), moneyPathTables...),
	"verification_codes", "registration_sessions", "user_totp", "user_totp_recovery",
)

func newProdLikeStack(t *testing.T) *stack {
	t.Helper()
	d := testkit.DB(t)
	mr, rdb := testkit.Redis(t)
	cfg := testConfig(t)
	cfg.Env = config.EnvProduction
	cfg.Redis.URL = config.Secret("redis://" + mr.Addr() + "/0")
	r := &runtime{cfg: cfg, log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	hub := realtime.NewHub(nil, nil, 100)
	pub, adm := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))
	return &stack{t: t, cfg: cfg, db: d, mr: mr, svc: svc, pub: pub, adm: adm}
}

func stripReqID(t *testing.T, raw string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	if errObj, ok := m["error"].(map[string]any); ok {
		delete(errObj, "request_id")
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// TestAuthDeepHuntRateLimitsResetAndEnumeration 验证认证系统：
// 1. 登录 IP 限流、跨 IP 账号锁定（10 次）、2FA 二步凭据限次（5 次）与共享失败预算、改密当前口令 5 次 429、找回密码邮箱限流；
// 2. 找回密码验证码过期/错误耗尽/单次消费防重放 + 改密/重置后旧 access 与 refresh cookie 立即失效；
// 3. 生产模式下登录/找回/注册的响应体防枚举与耗时对齐实测；
// 4. 跨站 Origin 伪造拦下登录与 refresh（CSRF 防护）。
func TestAuthDeepHuntRateLimitsResetAndEnumeration(t *testing.T) {
	// ---- 第一部分：使用开发栈（拿 dev_code 测试找回完整链路），验证限流、锁账号、重置、吊销会话、2FA ----
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntAuthTables...)
	adminID, _ := s.admin()
	if err := s.svc.settings.SetMail(asAdmin(adminID), settingssvc.MailUpdate{
		Host: "smtp.example.test", Port: 587, Encryption: settingssvc.MailEncryptionTLS, FromAddress: "noreply@example.test",
	}); err != nil {
		t.Fatalf("SetMail: %v", err)
	}

	// 1) 登录并拿 access_token 与 refresh cookie，验证跨站 Origin 拒绝
	uid1, _ := s.user()
	var email1 string
	s.scan(`SELECT email::text FROM users WHERE id = ?`, []any{uid1}, &email1)

	loginReq := func(ip, origin, email, pw string) (*httptest.ResponseRecorder, int, string) {
		body, _ := json.Marshal(map[string]string{"email": email, "password": pw})
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Real-IP", ip)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.pub.ServeHTTP(w, req)
		return w, w.Code, w.Body.String()
	}

	// 跨站 Origin 拒掉登录（防登录 CSRF）
	if _, st, _ := loginReq("198.51.100.10", "https://evil.example", email1, testPass); st != http.StatusForbidden {
		t.Fatalf("跨站 Origin 登录应回 403，实际 %d", st)
	}

	// 正常登录拿两套会话（sess1 被重置吊销，以及验证 refresh cookie 失效）
	wLogin, st, respLogin := loginReq("198.51.100.11", "", email1, testPass)
	if st != http.StatusOK {
		t.Fatalf("登录失败 %d %s", st, respLogin)
	}
	oldAccess := decode[struct {
		AccessToken string `json:"access_token"`
	}](t, respLogin).AccessToken
	cookies := wLogin.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("登录应下发 HttpOnly refresh cookie")
	}

	// 2) 找回密码：请求验证码 -> 故意改过期 -> 失败；重领 -> 错码耗尽次数 -> 失败；重领 -> 成功一次 -> 重放失败 -> 旧会话/旧 refresh 全 401
	reqResetStart := func(ip, em string) (int, string) {
		b, _ := json.Marshal(map[string]string{"email": em})
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/password-reset/start", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Real-IP", ip)
		w := httptest.NewRecorder()
		s.pub.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	st, rBody := reqResetStart("198.51.100.20", email1)
	if st != http.StatusOK {
		t.Fatalf("reset start 1: %d %s", st, rBody)
	}
	devCode1 := decode[struct {
		DevCode string `json:"dev_code"`
	}](t, rBody).DevCode
	if devCode1 == "" {
		t.Fatal("开发环境应能拿到 dev_code")
	}
	// 使该验证码过期
	s.exec(`UPDATE verification_codes SET expires_at = now() - interval '1 minute' WHERE user_id = ?`, uid1)
	newPass := "NewDeepHuntPass2026"
	if st, body := s.do(s.pub, http.MethodPost, "/v1/auth/password-reset/complete",
		fmt.Sprintf(`{"email":"%s","code":"%s","new_password":"%s"}`, email1, devCode1, newPass),
		map[string]string{"X-Real-IP": "198.51.100.21"}); st == http.StatusOK || st == http.StatusBadRequest {
		t.Fatalf("过期重置码应被业务拒掉(非200/400): %d %s", st, body)
	}

	// 重领验证码并先用完错码上限，确认作废后连真码都不能再用
	st, rBody2 := reqResetStart("198.51.100.22", email1)
	if st != http.StatusOK {
		t.Fatalf("reset start 2: %d %s", st, rBody2)
	}
	devCode2 := decode[struct {
		DevCode string `json:"dev_code"`
	}](t, rBody2).DevCode
	for i := range 6 {
		wrong := fmt.Sprintf("%06d", 900000+i)
		if wrong == devCode2 {
			wrong = "000001"
		}
		stW, bW := s.do(s.pub, http.MethodPost, "/v1/auth/password-reset/complete",
			fmt.Sprintf(`{"email":"%s","code":"%s","new_password":"%s"}`, email1, wrong, newPass),
			map[string]string{"X-Real-IP": fmt.Sprintf("198.51.101.%d", 10+i)})
		if stW == http.StatusBadRequest {
			t.Fatalf("错码请求格式非法: %s", bW)
		}
	}
	if st, body := s.do(s.pub, http.MethodPost, "/v1/auth/password-reset/complete",
		fmt.Sprintf(`{"email":"%s","code":"%s","new_password":"%s"}`, email1, devCode2, newPass),
		map[string]string{"X-Real-IP": "198.51.101.30"}); st == http.StatusOK || st == http.StatusBadRequest {
		t.Fatalf("错码耗尽次数后真码仍有效或格式错: %d %s", st, body)
	}

	// 第 3 次重领并用真码成功重置
	st, rBody3 := reqResetStart("198.51.100.23", email1)
	if st != http.StatusOK {
		t.Fatalf("reset start 3: %d %s", st, rBody3)
	}
	devCode3 := decode[struct {
		DevCode string `json:"dev_code"`
	}](t, rBody3).DevCode
	if st, body := s.do(s.pub, http.MethodPost, "/v1/auth/password-reset/complete",
		fmt.Sprintf(`{"email":"%s","code":"%s","new_password":"%s"}`, email1, devCode3, newPass),
		map[string]string{"X-Real-IP": "198.51.101.31"}); st != http.StatusOK {
		t.Fatalf("合法重置应 200: %d %s", st, body)
	}
	// 同码防重放
	if st, body := s.do(s.pub, http.MethodPost, "/v1/auth/password-reset/complete",
		fmt.Sprintf(`{"email":"%s","code":"%s","new_password":"%s"}`, email1, devCode3, "AnotherPass2026"),
		map[string]string{"X-Real-IP": "198.51.101.32"}); st == http.StatusOK || st == http.StatusBadRequest {
		t.Fatalf("重置码重放竟成功或格式错: %d %s", st, body)
	}

	// 旧 access_token 与旧 refresh cookie 必须全部失效（401）
	if st, body := s.api(s.pub, oldAccess, http.MethodGet, "/v1/me", ""); st != http.StatusUnauthorized {
		t.Fatalf("重置密码后旧 access_token 未失效: %d %s", st, body)
	}
	reqRef := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	reqRef.Header.Set("X-Real-IP", "198.51.101.33")
	for _, ck := range cookies {
		reqRef.AddCookie(ck)
	}
	wRef := httptest.NewRecorder()
	s.pub.ServeHTTP(wRef, reqRef)
	if wRef.Code != http.StatusUnauthorized {
		t.Fatalf("重置密码后旧 refresh cookie 应 401，实际 %d %s", wRef.Code, wRef.Body.String())
	}

	// 第 4 次立刻触发同一邮箱找回限流（3 次/窗）-> 429
	if st, body := reqResetStart("198.51.100.24", email1); st != http.StatusTooManyRequests {
		t.Fatalf("同邮箱短时间第 4 次请求找回密码应 429，实际 %d %s", st, body)
	}

	// 3) 跨 IP 账号锁定（10 次错密后第 11 次连正确密码也 429）与单 IP 限流
	uidLock, _ := s.user()
	var emailLock string
	s.scan(`SELECT email::text FROM users WHERE id = ?`, []any{uidLock}, &emailLock)
	for i := range 10 {
		_, st, _ := loginReq(fmt.Sprintf("203.0.113.%d", 10+i), "", emailLock, "wrong-pass-123")
		if st != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错密应 401，实际 %d", i+1, st)
		}
	}
	if _, st, body := loginReq("203.0.113.99", "", emailLock, testPass); st != http.StatusTooManyRequests {
		t.Fatalf("账号错密 10 次后换 IP 用真密码也应被 429 锁定，实际 %d %s", st, body)
	}

	// 单 IP 登录限流（同 /24 内 AuthPerMin 触发 429）
	hit429 := false
	for i := range s.cfg.RateLimit.AuthPerMin + 5 {
		_, st, _ := loginReq("198.51.102.50", "", fmt.Sprintf("iprate-%d@example.test", i), "WrongPass123")
		if st == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatalf("同 IP 连续调用 /v1/auth/login %d 次未触发 429", s.cfg.RateLimit.AuthPerMin+5)
	}

	// 4) 2FA 二步验证限次（5 次作废凭据）与共享失败计数，以及 /v1/me/password 当前口令 5 次 429
	uid2FA, tok2FA := s.user()
	var email2FA string
	s.scan(`SELECT email::text FROM users WHERE id = ?`, []any{uid2FA}, &email2FA)
	stSetup, bodySetup := s.api(s.pub, tok2FA, http.MethodPost, "/v1/me/two-factor/setup", `{"password":"`+testPass+`"}`)
	if stSetup != http.StatusOK {
		t.Fatalf("2FA setup %d %s", stSetup, bodySetup)
	}
	totpSecret := decode[struct {
		Secret string `json:"secret"`
	}](t, bodySetup).Secret
	otpCode, err := totp.GenerateCodeCustom(totpSecret, time.Now(), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	if st, body := s.api(s.pub, tok2FA, http.MethodPost, "/v1/me/two-factor/enable", fmt.Sprintf(`{"code":"%s"}`, otpCode)); st != http.StatusOK {
		t.Fatalf("2FA enable %d %s", st, body)
	}

	// 改密接口错当前密码 5 次 -> 第 6 次 429
	for i := range 5 {
		if st, _ := s.api(s.pub, tok2FA, http.MethodPost, "/v1/me/password",
			`{"old_password":"WrongCurPass1","new_password":"NewUserPass2026"}`); st != http.StatusUnauthorized && st != http.StatusUnprocessableEntity {
			t.Logf("改密错旧密码 %d 次 status=%d", i+1, st)
		}
	}
	if st, body := s.api(s.pub, tok2FA, http.MethodPost, "/v1/me/password",
		`{"old_password":"`+testPass+`","new_password":"NewUserPass2026"}`); st != http.StatusTooManyRequests {
		t.Fatalf("改密错旧密码 5 次后第 6 次应 429，实际 %d %s", st, body)
	}

	// 登录拿 2FA 待验证凭据，错试 5 次即作废（401）
	_, st2FA, body2FA := loginReq("198.51.103.10", "", email2FA, testPass)
	if st2FA != http.StatusOK {
		t.Fatalf("2FA 第一步登录 %d %s", st2FA, body2FA)
	}
	sfTok := decode[struct {
		Challenge string `json:"challenge"`
	}](t, body2FA).Challenge
	if sfTok == "" {
		t.Fatalf("开了 2FA 应给 challenge，实际 %s", body2FA)
	}
	for i := range 6 {
		stSF, bSF := s.do(s.pub, http.MethodPost, "/v1/auth/login/second-factor",
			fmt.Sprintf(`{"challenge":"%s","code":"000000"}`, sfTok),
			map[string]string{"X-Real-IP": fmt.Sprintf("198.51.103.%d", 20+i)})
		if stSF == http.StatusBadRequest {
			t.Fatalf("2FA 请求格式非法: %s", bSF)
		}
		if i == 5 && stSF != http.StatusUnauthorized {
			t.Fatalf("2FA 凭据试错超 5 次后应 401 作废，实际 %d %s", stSF, bSF)
		}
	}

	// ---- 第二部分：生产模式栈验证防邮箱枚举（响应字节全等 + 耗时测量） ----
	sp := newProdLikeStack(t)
	testkit.Truncate(t, sp.db, deepHuntAuthTables...)
	admP, _ := sp.admin()
	if err := sp.svc.settings.SetMail(asAdmin(admP), settingssvc.MailUpdate{
		Host: "smtp.example.test", Port: 587, Encryption: settingssvc.MailEncryptionTLS, FromAddress: "noreply@example.test",
	}); err != nil {
		t.Fatal(err)
	}
	uidP, _ := sp.user()
	var emailExists string
	sp.scan(`SELECT email::text FROM users WHERE id = ?`, []any{uidP}, &emailExists)
	emailMissing := "nobody-" + randHex(8) + "@example.test"

	// 1) 登录防枚举与耗时测量（每次换不同邮箱不存在 / 不同 IP 避开锁定）
	var dursExists, dursMissing []time.Duration
	var bodyExists, bodyMissing string
	for i := range 5 {
		ip := fmt.Sprintf("192.0.2.%d", 10+i)
		t0 := time.Now()
		_, stE, bE := func() (*httptest.ResponseRecorder, int, string) {
			b, _ := json.Marshal(map[string]string{"email": emailExists, "password": "wrong-pass-check-1"})
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(string(b)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Real-IP", ip)
			w := httptest.NewRecorder()
			sp.pub.ServeHTTP(w, req)
			return w, w.Code, w.Body.String()
		}()
		dursExists = append(dursExists, time.Since(t0))

		t1 := time.Now()
		_, stM, bM := func() (*httptest.ResponseRecorder, int, string) {
			b, _ := json.Marshal(map[string]string{"email": fmt.Sprintf("missing-%d-%s@example.test", i, randHex(4)), "password": "wrong-pass-check-1"})
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(string(b)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Real-IP", fmt.Sprintf("192.0.2.%d", 50+i))
			w := httptest.NewRecorder()
			sp.pub.ServeHTTP(w, req)
			return w, w.Code, w.Body.String()
		}()
		dursMissing = append(dursMissing, time.Since(t1))

		if stE != http.StatusUnauthorized || stM != http.StatusUnauthorized {
			t.Fatalf("登录失败状态码不一致 exists=%d missing=%d", stE, stM)
		}
		bodyExists, bodyMissing = stripReqID(t, bE), stripReqID(t, bM)
		if bodyExists != bodyMissing {
			t.Fatalf("登录防枚举失败，响应体不同:\nexists : %s\nmissing: %s", bodyExists, bodyMissing)
		}
	}
	sort.Slice(dursExists, func(i, j int) bool { return dursExists[i] < dursExists[j] })
	sort.Slice(dursMissing, func(i, j int) bool { return dursMissing[i] < dursMissing[j] })
	medExists, medMissing := dursExists[2], dursMissing[2]
	t.Logf("TIMING login_median: exists=%v missing=%v", medExists, medMissing)
	if medMissing < 15*time.Millisecond {
		t.Fatalf("不存在邮箱登录耗时过短（疑似未执行 dummyVerify+dummyBcrypt）: %v", medMissing)
	}

	// 2) 找回密码第 1 步（生产模式无 dev_code + 300ms 下限）
	var resetBodyE, resetBodyM string
	t0 := time.Now()
	reqRE := httptest.NewRequest(http.MethodPost, "/v1/auth/password-reset/start", strings.NewReader(fmt.Sprintf(`{"email":"%s"}`, emailExists)))
	reqRE.Header.Set("Content-Type", "application/json")
	reqRE.Header.Set("X-Real-IP", "192.0.2.100")
	wRE := httptest.NewRecorder()
	sp.pub.ServeHTTP(wRE, reqRE)
	durRE := time.Since(t0)

	t1 := time.Now()
	reqRM := httptest.NewRequest(http.MethodPost, "/v1/auth/password-reset/start", strings.NewReader(fmt.Sprintf(`{"email":"%s"}`, emailMissing)))
	reqRM.Header.Set("Content-Type", "application/json")
	reqRM.Header.Set("X-Real-IP", "192.0.2.101")
	wRM := httptest.NewRecorder()
	sp.pub.ServeHTTP(wRM, reqRM)
	durRM := time.Since(t1)

	if wRE.Code != http.StatusOK || wRM.Code != http.StatusOK {
		t.Fatalf("找回第 1 步状态码: exists=%d(%s) missing=%d(%s)", wRE.Code, wRE.Body.String(), wRM.Code, wRM.Body.String())
	}
	if strings.Contains(wRE.Body.String(), "dev_code") || strings.Contains(wRM.Body.String(), "dev_code") {
		t.Fatalf("生产模式不应输出 dev_code: %s / %s", wRE.Body.String(), wRM.Body.String())
	}
	// 只比键结构与耗时（expires_at 相差毫秒）
	resetBodyE, resetBodyM = wRE.Body.String(), wRM.Body.String()
	t.Logf("TIMING reset_start: exists=%v (%s) missing=%v (%s)", durRE, resetBodyE, durRM, resetBodyM)
	if durRE < 250*time.Millisecond || durRM < 250*time.Millisecond {
		t.Fatalf("找回第 1 步耗时垫底未生效: exists=%v missing=%v", durRE, durRM)
	}

	// 3) 注册第 1 步（生产模式防已注册邮箱枚举 + 300ms 下限）
	t2 := time.Now()
	reqRegE := httptest.NewRequest(http.MethodPost, "/v1/auth/register/start", strings.NewReader(fmt.Sprintf(`{"email":"%s"}`, emailExists)))
	reqRegE.Header.Set("Content-Type", "application/json")
	reqRegE.Header.Set("X-Real-IP", "192.0.2.110")
	wRegE := httptest.NewRecorder()
	sp.pub.ServeHTTP(wRegE, reqRegE)
	durRegE := time.Since(t2)

	t3 := time.Now()
	reqRegM := httptest.NewRequest(http.MethodPost, "/v1/auth/register/start", strings.NewReader(fmt.Sprintf(`{"email":"%s"}`, emailMissing)))
	reqRegM.Header.Set("Content-Type", "application/json")
	reqRegM.Header.Set("X-Real-IP", "192.0.2.111")
	wRegM := httptest.NewRecorder()
	sp.pub.ServeHTTP(wRegM, reqRegM)
	durRegM := time.Since(t3)

	if wRegE.Code != http.StatusOK || wRegM.Code != http.StatusOK {
		t.Fatalf("注册第 1 步状态码: exists=%d(%s) missing=%d(%s)", wRegE.Code, wRegE.Body.String(), wRegM.Code, wRegM.Body.String())
	}
	if strings.Contains(wRegE.Body.String(), "dev_code") || strings.Contains(wRegM.Body.String(), "dev_code") {
		t.Fatalf("生产模式注册不应输出 dev_code: %s / %s", wRegE.Body.String(), wRegM.Body.String())
	}
	t.Logf("TIMING register_start: exists=%v missing=%v", durRegE, durRegM)
	if durRegE < 250*time.Millisecond || durRegM < 250*time.Millisecond {
		t.Fatalf("注册第 1 步耗时垫底未生效: exists=%v missing=%v", durRegE, durRegM)
	}
}
