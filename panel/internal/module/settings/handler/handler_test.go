package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type fakeSettings struct {
	site     service.Site
	policy   service.Registration
	mailOK   bool
	switches []service.Switch
	// 名单改动：记下最后一次调用，accountErr 是要回的错
	addedAccount, removedAccount string
	accountErr                   error
	enabled                      map[string]bool
	enabledErr                   error

	setSiteVal      service.Site
	setSwitchCode   string
	setSwitchEn     bool
	setSwitchReason string
	setSiteErr      error

	supportRules service.SupportRules
	fallback     string
	nodeURL      string
	transport    []string
	signup       service.Signup
}

func (f *fakeSettings) SiteURLFallback() string              { return f.fallback }
func (f *fakeSettings) NodeURL(context.Context) string       { return f.nodeURL }
func (f *fakeSettings) NodeURLStored(context.Context) string { return f.nodeURL }
func (f *fakeSettings) NodeTransportOrder(context.Context) ([]string, error) {
	if f.transport == nil {
		return service.DefaultNodeTransportOrder(), nil
	}
	return f.transport, nil
}
func (f *fakeSettings) SetDomains(_ context.Context, nodeURL *string, order *[]string) error {
	if nodeURL != nil {
		f.nodeURL = *nodeURL
	}
	if order != nil {
		f.transport = *order
	}
	return nil
}

func (f *fakeSettings) Site(ctx context.Context) (service.Site, error) {
	return f.site, nil
}

func (f *fakeSettings) SetSite(ctx context.Context, u service.SiteUpdate) error {
	if f.setSiteErr != nil {
		return f.setSiteErr
	}
	v := f.site
	if u.Name != nil {
		v.Name = *u.Name
	}
	if u.Timezone != nil {
		v.Timezone = *u.Timezone
	}
	if u.SEOKeywords != nil {
		v.SEOKeywords = *u.SEOKeywords
	}
	if u.SEODescription != nil {
		v.SEODescription = *u.SEODescription
	}
	if u.AllowIndexing != nil {
		v.AllowIndexing = *u.AllowIndexing
	}
	if u.URL != nil {
		v.URL = *u.URL
	}
	f.setSiteVal = v
	f.site = v
	return nil
}

func (f *fakeSettings) RegistrationPolicy(ctx context.Context) (service.Registration, error) {
	return f.policy, nil
}

func (f *fakeSettings) MailConfigured(ctx context.Context) (bool, error) {
	return f.mailOK, nil
}

func (f *fakeSettings) AddSwitchAccount(ctx context.Context, code, email string) error {
	f.addedAccount = code + " " + email
	return f.accountErr
}

func (f *fakeSettings) RemoveSwitchAccount(ctx context.Context, code string, userID uuid.UUID) error {
	f.removedAccount = code + " " + userID.String()
	return f.accountErr
}

func (f *fakeSettings) Switches(ctx context.Context) ([]service.Switch, error) {
	return f.switches, nil
}

func (f *fakeSettings) SetSwitch(ctx context.Context, code string, enabled bool, reason string) error {
	f.setSwitchCode = code
	f.setSwitchEn = enabled
	f.setSwitchReason = reason
	return nil
}

func (f *fakeSettings) SwitchEnabled(ctx context.Context, code string) (bool, error) {
	if f.enabledErr != nil {
		return false, f.enabledErr
	}
	if f.enabled == nil {
		return true, nil
	}
	v, ok := f.enabled[code]
	if !ok {
		return true, nil
	}
	return v, nil
}

func (f *fakeSettings) SupportRules(ctx context.Context) (service.SupportRules, error) {
	return f.supportRules, nil
}

func (f *fakeSettings) SetSupportRules(ctx context.Context, u service.SupportRulesUpdate) error {
	f.supportRules.WaitForReply = u.WaitForReply
	f.supportRules.MaxOpenTickets = u.MaxOpenTickets
	if u.FormNotice != nil {
		f.supportRules.FormNotice = *u.FormNotice
	}
	if u.AutoReply != nil {
		f.supportRules.AutoReply = *u.AutoReply
	}
	if u.AutoCloseHours != nil {
		f.supportRules.AutoCloseHours = *u.AutoCloseHours
	}
	return nil
}

func (f *fakeSettings) SignupWithoutSecret(ctx context.Context) (service.Signup, error) {
	s := f.signup
	if s.EmailSuffixes == nil {
		s.EmailSuffixes = []string{}
	}
	return s, nil
}

func (f *fakeSettings) SetSignup(ctx context.Context, u service.SignupUpdate) error {
	return nil
}

func testKit(h *Handler) route.Kit {
	return route.Kit{
		// 后台不分权限：带 X-Test-Auth: 1 就当已登录的后台主体
		RequireAuth: func(c *gin.Context) {
			if c.GetHeader("X-Test-Auth") != "1" {
				httpx.Fail(c, errs.New(errs.Unauthorized))
				return
			}
			c.Next()
		},
		Switch: h.Switch,
	}
}

func do(e http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, r)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body.Error.Code
}

func TestSiteConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		policy: service.Registration{
			Mode:              service.RegistrationOpen,
			EmailVerification: true,
		},
		mailOK: true,
		site:   service.Site{Timezone: "Asia/Tokyo"},
	}
	h := New(&fakeReseller{fakeSettings: *fake, v: service.ResellerSettings{Enabled: true}})
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterPublic(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/site-config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 5 || m["reseller_enabled"] != true || m["timezone"] != "Asia/Tokyo" {
		t.Fatalf("keys %d: %v", len(m), m)
	}
	if m["registration_mode"] != service.RegistrationOpen {
		t.Fatalf("registration_mode %v", m["registration_mode"])
	}
	if m["email_verification"] != true {
		t.Fatalf("email_verification %v", m["email_verification"])
	}
	if m["password_reset"] != true {
		t.Fatalf("password_reset %v", m["password_reset"])
	}
}

func TestSiteConfigMailPaused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		policy: service.Registration{
			Mode:              service.RegistrationOpen,
			EmailVerification: true,
		},
		mailOK:  true,
		enabled: map[string]bool{service.SwitchNotifyEmail: false},
	}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterPublic(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/site-config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["password_reset"] != false {
		t.Fatalf("password_reset %v", m["password_reset"])
	}
	if m["email_verification"] != true {
		t.Fatalf("email_verification %v", m["email_verification"])
	}
}

func TestSignupConfigMailPaused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		mailOK:  true,
		signup:  service.Signup{MailLinkLogin: true},
		enabled: map[string]bool{service.SwitchNotifyEmail: true},
	}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterPublic(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/signup-config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var on map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &on); err != nil {
		t.Fatal(err)
	}
	if on["mail_link_login"] != true {
		t.Fatalf("mail on: %v", on["mail_link_login"])
	}

	fake.enabled = map[string]bool{service.SwitchNotifyEmail: false}
	rec = do(e, http.MethodGet, "/v1/signup-config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var off map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &off); err != nil {
		t.Fatal(err)
	}
	if off["mail_link_login"] != false {
		t.Fatalf("mail paused: %v", off["mail_link_login"])
	}
}

// 后台登录页登录前取人机验证设置：不要登录；只给服务商与 site key，不带 secret、不带用户端注册的其他设置。
func TestAdminLoginConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{signup: service.Signup{
		CaptchaProvider: service.CaptchaTurnstile, CaptchaSiteKey: "site-key-1", CaptchaSecret: "must-not-leak",
		EmailSuffixWhitelistEnabled: true, EmailSuffixes: []string{"example.com"},
	}}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/login-config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "must-not-leak") || strings.Contains(body, "example.com") {
		t.Fatalf("leaked: %s", body)
	}
	var m struct {
		Captcha *struct {
			Provider string `json:"provider"`
			SiteKey  string `json:"site_key"`
		} `json:"captcha"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Captcha == nil || m.Captcha.Provider != service.CaptchaTurnstile || m.Captcha.SiteKey != "site-key-1" {
		t.Fatalf("captcha %+v", m.Captcha)
	}

	fake.signup = service.Signup{}
	rec = do(e, http.MethodGet, "/v1/login-config", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"captcha":null`) {
		t.Fatalf("off: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGetSiteRequiresAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{site: service.Site{Name: "N", Timezone: "Asia/Shanghai"}}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/settings/site", "", nil)
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "unauthorized" {
		t.Fatalf("status %d code %s", rec.Code, errCode(t, rec))
	}

	rec = do(e, http.MethodGet, "/v1/settings/site", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var sr siteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	if sr.Timezone != "Asia/Shanghai" || sr.Name != "N" {
		t.Fatalf("site %+v", sr)
	}
}

func TestSetSite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		site: service.Site{Name: "Keep", Timezone: "UTC"},
	}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	hdrs := map[string]string{
		"X-Test-Auth": "1",
	}

	rec := do(e, http.MethodPost, "/v1/settings/site", `{"timezone":"Asia/Tokyo"}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.setSiteVal.Name != "Keep" || fake.setSiteVal.Timezone != "Asia/Tokyo" {
		t.Fatalf("setSite %+v", fake.setSiteVal)
	}
	var sr siteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil || sr != (siteResponse{Name: "Keep", Timezone: "Asia/Tokyo"}) {
		t.Fatalf("set site response %s", rec.Body.String())
	}

	// 只改站点名：时区保持
	rec = do(e, http.MethodPost, "/v1/settings/site", `{"name":"夜海加速"}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.setSiteVal.Name != "夜海加速" || fake.setSiteVal.Timezone != "Asia/Tokyo" {
		t.Fatalf("setSite name only %+v", fake.setSiteVal)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil || sr != (siteResponse{Name: "夜海加速", Timezone: "Asia/Tokyo"}) {
		t.Fatalf("set name response %s", rec.Body.String())
	}

	rec = do(e, http.MethodPost, "/v1/settings/site", `{"timezone":"x","extra":1}`, hdrs)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "bad_request" {
		t.Fatalf("status %d code %s", rec.Code, errCode(t, rec))
	}

	rec = do(e, http.MethodPost, "/v1/settings/site", `{"seo_keywords":"加速, 节点","allow_indexing":true}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("seo post status %d body %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	if sr.SEOKeywords != "加速, 节点" || !sr.AllowIndexing || sr.Name != "夜海加速" {
		t.Fatalf("seo response %+v", sr)
	}

	// 主域名：原样交给 service，回显存的值与安装时的地址
	fake.fallback = "https://panel.example.test"
	rec = do(e, http.MethodPost, "/v1/settings/site", `{"url":"https://new.example.test"}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("url post status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.setSiteVal.URL != "https://new.example.test" || fake.setSiteVal.Name != "夜海加速" {
		t.Fatalf("setSite url %+v", fake.setSiteVal)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil || sr.URL != "https://new.example.test" || sr.URLFallback != "https://panel.example.test" {
		t.Fatalf("url response %s", rec.Body.String())
	}

	// 连通核对不过：service 的字段错误原样回 422
	fake.setSiteErr = errs.Invalid(map[string]string{"url": "这个地址打不开本面板"})
	rec = do(e, http.MethodPost, "/v1/settings/site", `{"url":"https://typo.example.test"}`, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "这个地址打不开本面板") {
		t.Fatalf("url 422 status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestListSwitchesJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		switches: []service.Switch{
			{Code: "a", Enabled: true, Reason: nil},
		},
	}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/switches", "", map[string]string{"X-Test-Auth": "1"})
	if !strings.Contains(rec.Body.String(), `"reason":null`) {
		t.Fatalf("body %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "essential") {
		t.Fatalf("response must not contain essential: %s", rec.Body.String())
	}

	fake.switches = nil
	rec = do(e, http.MethodGet, "/v1/switches", "", map[string]string{"X-Test-Auth": "1"})
	if !strings.Contains(rec.Body.String(), `"switches":[]`) {
		t.Fatalf("body %s", rec.Body.String())
	}
}

func TestSetSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	hdrs := map[string]string{
		"X-Test-Auth": "1",
	}
	rec := do(e, http.MethodPost, "/v1/switches/billing.checkout", `{"enabled":false,"reason":"维护"}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var out setSwitchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Enabled {
		t.Fatalf("resp %+v", out)
	}
	if fake.setSwitchCode != service.SwitchBillingCheckout || fake.setSwitchEn || fake.setSwitchReason != "维护" {
		t.Fatalf("setSwitch %q %v %q", fake.setSwitchCode, fake.setSwitchEn, fake.setSwitchReason)
	}
}

func TestSwitchMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{enabled: map[string]bool{service.SwitchBillingCheckout: false}}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	okHandler := func(c *gin.Context) { httpx.OK(c, gin.H{"ok": true}) }
	e.POST("/v1/orders", h.Switch(service.SwitchBillingCheckout), okHandler)

	rec := do(e, http.MethodPost, "/v1/orders", "", nil)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "service_unavailable" {
		t.Fatalf("status %d code %s", rec.Code, errCode(t, rec))
	}
	var errBody struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errBody.Error.Message != "下单与支付暂停中，请稍后再试" {
		t.Fatalf("message %q", errBody.Error.Message)
	}

	fake.enabledErr = context.Canceled
	rec = do(e, http.MethodPost, "/v1/orders", "", nil)
	if rec.Code != http.StatusInternalServerError || errCode(t, rec) != "internal_error" {
		t.Fatalf("status %d code %s", rec.Code, errCode(t, rec))
	}

	fake.enabledErr = nil
	fake.enabled[service.SwitchBillingCheckout] = true
	rec = do(e, http.MethodPost, "/v1/orders", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestAdminWritesGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{
		site:    service.Site{Timezone: "UTC"},
		enabled: map[string]bool{service.SwitchAdminWrites: false},
	}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors(), h.AdminWritesGate())
	h.RegisterAdmin(e.Group("/admin-x/v1"), testKit(h))
	e.POST("/admin-x/v1/auth/login", func(c *gin.Context) { httpx.OK(c, gin.H{}) })
	e.POST("/admin-x/v1/auth/staff", func(c *gin.Context) { httpx.OK(c, gin.H{}) })

	hdrs := map[string]string{
		"X-Test-Auth": "1",
	}
	rec := do(e, http.MethodPost, "/admin-x/v1/settings/site", `{"timezone":"X"}`, hdrs)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "service_unavailable" {
		t.Fatalf("post site status %d", rec.Code)
	}
	var errBody struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errBody.Error.Message != "管理端只读模式" {
		t.Fatalf("message %q", errBody.Error.Message)
	}

	rec = do(e, http.MethodGet, "/admin-x/v1/settings/site", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("get site status %d", rec.Code)
	}

	rec = do(e, http.MethodPost, "/admin-x/v1/switches/admin.writes", `{"enabled":true,"reason":""}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("post switch status %d body %s", rec.Code, rec.Body.String())
	}

	rec = do(e, http.MethodPost, "/admin-x/v1/auth/login", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth login status %d", rec.Code)
	}

	// /auth/ 下没登记的写接口照样受只读模式约束
	rec = do(e, http.MethodPost, "/admin-x/v1/auth/staff", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("auth staff status %d", rec.Code)
	}

	fake.enabled[service.SwitchAdminWrites] = true
	rec = do(e, http.MethodPost, "/admin-x/v1/settings/site", `{"timezone":"Y"}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("post site when writes on status %d", rec.Code)
	}
}

func TestSupportRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	hdrs := map[string]string{
		"X-Test-Auth": "1",
	}

	rec := do(e, http.MethodPost, "/v1/settings/support", `{"wait_for_reply":true,"max_open_tickets":8}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("post status %d body %s", rec.Code, rec.Body.String())
	}

	rec = do(e, http.MethodGet, "/v1/settings/support", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("get status %d", rec.Code)
	}
	var out supportRulesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.WaitForReply || out.MaxOpenTickets != 8 {
		t.Fatalf("rules %+v", out)
	}

	rec = do(e, http.MethodPost, "/v1/settings/support", `{"wait_for_reply":true}`, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || errCode(t, rec) != "validation_failed" {
		t.Fatalf("status %d code %s body %s", rec.Code, errCode(t, rec), rec.Body.String())
	}

	// 工单页提示：传了就写；不传（旧版后台页面）保留原值；传空串清空
	rec = do(e, http.MethodPost, "/v1/settings/support", `{"wait_for_reply":true,"max_open_tickets":8,"form_notice":"先更新订阅","auto_reply":"请附截图","auto_close_hours":24}`, hdrs)
	if rec.Code != http.StatusOK || fake.supportRules.FormNotice != "先更新订阅" || fake.supportRules.AutoReply != "请附截图" {
		t.Fatalf("set notice status %d rules %+v", rec.Code, fake.supportRules)
	}
	rec = do(e, http.MethodPost, "/v1/settings/support", `{"wait_for_reply":false,"max_open_tickets":6}`, hdrs)
	if rec.Code != http.StatusOK || fake.supportRules.FormNotice != "先更新订阅" || fake.supportRules.MaxOpenTickets != 6 {
		t.Fatalf("omit notice status %d rules %+v", rec.Code, fake.supportRules)
	}
	out = supportRulesResponse{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.FormNotice != "先更新订阅" || out.AutoReply != "请附截图" || out.AutoCloseHours != 24 {
		t.Fatalf("response notice %+v err %v", out, err)
	}
	rec = do(e, http.MethodPost, "/v1/settings/support", `{"wait_for_reply":false,"max_open_tickets":6,"form_notice":""}`, hdrs)
	if rec.Code != http.StatusOK || fake.supportRules.FormNotice != "" {
		t.Fatalf("clear notice status %d rules %+v", rec.Code, fake.supportRules)
	}
}

// 名单接口：加入按邮箱、移出按 user_id，都回这个开关的最新状态；名单永远是数组。
func TestSwitchAccountRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uid := uuid.New()
	fake := &fakeSettings{switches: []service.Switch{
		{Code: service.SwitchReleaseNodeShop, AccountScoped: true, Accounts: []service.SwitchAccount{{UserID: uid, Email: "a@example.test", Active: true}}},
		{Code: service.SwitchBillingCheckout, Enabled: true},
	}}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	hdrs := map[string]string{"X-Test-Auth": "1"}

	rec := do(e, http.MethodPost, "/v1/switches/release.billing.node_shop/accounts", `{"email":"a@example.test"}`, hdrs)
	want := `{"code":"release.billing.node_shop","enabled":false,"reason":null,"account_scoped":true,"accounts":[{"user_id":"` + uid.String() + `","email":"a@example.test","active":true}]}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want || fake.addedAccount != "release.billing.node_shop a@example.test" {
		t.Fatalf("add %d %s %q", rec.Code, rec.Body.String(), fake.addedAccount)
	}
	rec = do(e, http.MethodDelete, "/v1/switches/release.billing.node_shop/accounts/"+uid.String(), "", hdrs)
	if rec.Code != http.StatusOK || fake.removedAccount != "release.billing.node_shop "+uid.String() {
		t.Fatalf("remove %d %q", rec.Code, fake.removedAccount)
	}
	if rec = do(e, http.MethodDelete, "/v1/switches/release.billing.node_shop/accounts/nope", "", hdrs); rec.Code != http.StatusNotFound {
		t.Fatalf("bad uuid %d", rec.Code)
	}
	if rec = do(e, http.MethodPost, "/v1/switches/release.billing.node_shop/accounts", `{"email":"a@example.test","x":1}`, hdrs); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field %d", rec.Code)
	}
	if rec = do(e, http.MethodPost, "/v1/switches/release.billing.node_shop/accounts", `{"email":"a@example.test"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth %d", rec.Code)
	}
	fake.accountErr = errs.Invalid(map[string]string{"email": "没有这个邮箱的账号"})
	rec = do(e, http.MethodPost, "/v1/switches/release.billing.node_shop/accounts", `{"email":"x@example.test"}`, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "没有这个邮箱的账号") {
		t.Fatalf("invalid %d %s", rec.Code, rec.Body.String())
	}

	rec = do(e, http.MethodGet, "/v1/switches", "", hdrs)
	if !strings.Contains(rec.Body.String(), `"code":"billing.checkout","enabled":true,"reason":null,"account_scoped":false,"accounts":[]`) {
		t.Fatalf("list %s", rec.Body.String())
	}
}
