package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

func httpCall(h http.Handler, method, path, body, token string, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("X-Real-IP", "203.0.113.50")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func registerAndLogin(t *testing.T, pub http.Handler, email, pass string) (uid string, token string, cookies []*http.Cookie) {
	t.Helper()
	r1 := httpCall(pub, http.MethodPost, "/v1/auth/register/start", `{"email":"`+email+`"}`, "", nil, nil)
	if r1.Code != http.StatusOK {
		t.Fatalf("register start %s: %d %s", email, r1.Code, r1.Body.String())
	}
	var startResp struct {
		RegToken string `json:"registration_token"`
		DevCode  string `json:"dev_code"`
	}
	if err := json.Unmarshal(r1.Body.Bytes(), &startResp); err != nil {
		t.Fatal(err)
	}
	r2 := httpCall(pub, http.MethodPost, "/v1/auth/register/complete",
		`{"registration_token":"`+startResp.RegToken+`","code":"`+startResp.DevCode+`","password":"`+pass+`"}`,
		"", nil, nil)
	if r2.Code != http.StatusCreated && r2.Code != http.StatusOK {
		t.Fatalf("register complete %s: %d %s", email, r2.Code, r2.Body.String())
	}
	var comp struct {
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(r2.Body.Bytes(), &comp)

	r3 := httpCall(pub, http.MethodPost, "/v1/auth/login",
		`{"email":"`+email+`","password":"`+pass+`"}`, "", nil, nil)
	if r3.Code != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, r3.Code, r3.Body.String())
	}
	var loginResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(r3.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}
	return comp.UserID, loginResp.AccessToken, r3.Result().Cookies()
}

func TestSecurityAuditHTTPBoundariesIDORAndConcurrency(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	testkit.Truncate(t, d,
		"ticket_attachments", "ticket_messages", "tickets",
		"idempotency_keys",
		"users",
	)
	t.Cleanup(func() {
		testkit.Truncate(t, d,
			"ticket_attachments", "ticket_messages", "tickets",
			"idempotency_keys",
			"users",
		)
	})
	cfg := testConfig(t)
	r := &runtime{cfg: cfg, log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	hub := realtime.NewHub(nil, nil, 100)
	pubEng, admEng := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))

	// 放宽或直接走默认限流（10 次/分钟足够建 A/B 两人）
	ctx := context.Background()

	userA, tokA, cookiesA := registerAndLogin(t, pubEng, "seca-usera@example.test", "StrongPass!2026a")
	_, tokB, _ := registerAndLogin(t, pubEng, "seca-userb@example.test", "StrongPass!2026b")

	// 1. Cookie 安全属性与响应安全头检查
	if len(cookiesA) == 0 {
		t.Fatal("login did not set refresh cookie")
	}
	for _, c := range cookiesA {
		if !c.HttpOnly {
			t.Errorf("cookie %s missing HttpOnly", c.Name)
		}
		if c.SameSite == http.SameSiteNoneMode || c.SameSite == 0 {
			t.Errorf("cookie %s weak SameSite=%v", c.Name, c.SameSite)
		}
	}

	probeHdr := httpCall(pubEng, http.MethodGet, "/v1/site-config", "", "", nil, nil)
	if probeHdr.Code != http.StatusOK {
		t.Fatalf("site-config status %d", probeHdr.Code)
	}
	if probeHdr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing X-Content-Type-Options: nosniff, got %q", probeHdr.Header().Get("X-Content-Type-Options"))
	}
	if probeHdr.Header().Get("X-Frame-Options") == "" {
		t.Errorf("missing X-Frame-Options header")
	}

	// 2. CSRF (CrossOriginProtection) 检查：跨站 Origin + Sec-Fetch-Site 携带有效 cookie 应被 403 拦截
	csrfRec := httpCall(pubEng, http.MethodPost, "/v1/auth/logout", "", "", cookiesA, map[string]string{
		"Origin":         "https://evil.attacker.example",
		"Sec-Fetch-Site": "cross-site",
	})
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST with Origin/Sec-Fetch-Site returned %d, expected 403 (%s)", csrfRec.Code, csrfRec.Body.String())
	}

	// 3. 越权边界：普通用户 Public JWT 调后台路由一律 401
	adminEndpoints := []struct{ m, p string }{
		{http.MethodGet, "/v1/users"},
		{http.MethodGet, "/v1/orders"},
		{http.MethodGet, "/v1/audit"},
		{http.MethodGet, "/v1/tickets"},
		{http.MethodPost, "/v1/settings/site"},
	}
	for _, ep := range adminEndpoints {
		rec := httpCall(admEng, ep.m, ep.p, "{}", tokA, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("public JWT accessing admin %s %s returned %d, want 401: %s", ep.m, ep.p, rec.Code, rec.Body.String())
		}
	}

	// 4. 非分销商：GET /v1/me/reseller 只回申请态（200），写入口 /open 应 403
	if r := httpCall(pubEng, http.MethodGet, "/v1/me/reseller", "", tokB, nil, nil); r.Code != http.StatusOK {
		t.Errorf("non-reseller GET /v1/me/reseller got %d, want 200", r.Code)
	} else if strings.Contains(r.Body.String(), `"status":"active"`) {
		t.Errorf("non-reseller should not look active: %s", r.Body.String())
	}
	if r := httpCall(pubEng, http.MethodPost, "/v1/me/reseller/open", `{"plan_id":"`+uuid.NewString()+`","price_id":"`+uuid.NewString()+`","count":1}`, tokB, nil, map[string]string{"Idempotency-Key": uuid.NewString()}); r.Code != http.StatusForbidden {
		t.Errorf("non-reseller POST /v1/me/reseller/open got %d, want 403", r.Code)
	}

	// 5. 工单 + 附件 IDOR + XSS/恶意外观类型拒绝 + 并发幂等
	// 5a. 伪造 SVG XSS 上传必须被 imagesafe 拒绝（422）
	var svgBuf bytes.Buffer
	mw := multipart.NewWriter(&svgBuf)
	fw, _ := mw.CreateFormFile("file", "evil.svg")
	_, _ = fw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`))
	_ = mw.Close()
	svgReq := httptest.NewRequest(http.MethodPost, "/v1/support/attachments", &svgBuf)
	svgReq.Header.Set("Authorization", "Bearer "+tokA)
	svgReq.Header.Set("Content-Type", mw.FormDataContentType())
	svgReq.Header.Set("X-Real-IP", "203.0.113.50")
	svgRec := httptest.NewRecorder()
	pubEng.ServeHTTP(svgRec, svgReq)
	if svgRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("SVG upload got %d, want 422: %s", svgRec.Code, svgRec.Body.String())
	}

	// 5b. 并发 8 路同 Idempotency-Key 建单：库里只能建出 1 张工单，绝不 500
	cats := svc.support.Categories()
	catCode := "general"
	if len(cats) > 0 {
		catCode = cats[0].Code
	}
	idemKey := "idem-" + uuid.NewString()
	const nConc = 8
	var wg sync.WaitGroup
	codes := make([]int, nConc)
	bodies := make([]string, nConc)
	ticketIDs := make([]string, nConc)
	for i := 0; i < nConc; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httpCall(pubEng, http.MethodPost, "/v1/support/tickets",
				`{"subject":"Support Audit <script>alert(1)</script>","category":"`+catCode+`","body":"detailed support test body message"}`,
				tokA, nil, map[string]string{"Idempotency-Key": idemKey})
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
			var out struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			ticketIDs[idx] = out.ID
		}(i)
	}
	wg.Wait()

	var tid string
	for i, c := range codes {
		if c >= 500 {
			t.Fatalf("concurrent idempotent ticket create returned 5xx (%d): %s", c, bodies[i])
		}
		if c == http.StatusCreated || c == http.StatusOK {
			if ticketIDs[i] != "" {
				if tid == "" {
					tid = ticketIDs[i]
				} else if tid != ticketIDs[i] {
					t.Fatalf("idempotency created multiple tickets: %s vs %s", tid, ticketIDs[i])
				}
			}
		}
	}
	if tid == "" {
		t.Fatalf("no ticket created across concurrent idempotent calls: %v %v", codes, bodies)
	}
	var dbCount int64
	if err := d.Conn(ctx).Raw(`SELECT count(*) FROM tickets WHERE user_id = ?`, userA).Row().Scan(&dbCount); err != nil {
		t.Fatal(err)
	}
	if dbCount != 1 {
		t.Fatalf("expected 1 ticket in DB after concurrent idempotent POST, got %d", dbCount)
	}

	// User A 上传真 PNG 附件到工单 tid
	var pngBuf bytes.Buffer
	mw2 := multipart.NewWriter(&pngBuf)
	fw2, _ := mw2.CreateFormFile("file", "pic.png")
	_, _ = fw2.Write(tinyPNG(t))
	_ = mw2.Close()
	pngReq := httptest.NewRequest(http.MethodPost, "/v1/support/tickets/"+tid+"/attachments", &pngBuf)
	pngReq.Header.Set("Authorization", "Bearer "+tokA)
	pngReq.Header.Set("Content-Type", mw2.FormDataContentType())
	pngReq.Header.Set("X-Real-IP", "203.0.113.50")
	pngRec := httptest.NewRecorder()
	pubEng.ServeHTTP(pngRec, pngReq)
	if pngRec.Code != http.StatusCreated {
		t.Fatalf("PNG upload failed: %d %s", pngRec.Code, pngRec.Body.String())
	}
	var upResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(pngRec.Body.Bytes(), &upResp)

	// 5c. User B 对 User A 工单与附件的 IDOR 检查
	for _, c := range []struct{ m, p, b string }{
		{http.MethodGet, "/v1/support/tickets/" + tid, ""},
		{http.MethodPost, "/v1/support/tickets/" + tid + "/reply", `{"body":"hijack"}`},
		{http.MethodPost, "/v1/support/tickets/" + tid + "/close", ""},
		{http.MethodGet, "/v1/support/tickets/" + tid + "/attachments/" + upResp.ID, ""},
	} {
		rec := httpCall(pubEng, c.m, c.p, c.b, tokB, nil, map[string]string{"Idempotency-Key": uuid.NewString()})
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
			t.Errorf("IDOR %s %s by User B returned %d (%s), want 403/404", c.m, c.p, rec.Code, rec.Body.String())
		}
	}

	// 6. 订单与订阅 IDOR（即便是随机/别人的 UUID 也必须 404/403，且不可越权操作或泄露是否存在）
	fakeOID := uuid.NewString()
	fakeSID := uuid.NewString()
	for _, c := range []struct{ m, p, b string }{
		{http.MethodGet, "/v1/orders/" + fakeOID, ""},
		{http.MethodPost, "/v1/orders/" + fakeOID + "/cancel", ""},
		{http.MethodGet, "/v1/me/subscriptions/" + fakeSID + "/nodes", ""},
		{http.MethodGet, "/v1/me/subscriptions/" + fakeSID + "/usage", ""},
	} {
		rec := httpCall(pubEng, c.m, c.p, c.b, tokB, nil, nil)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
			t.Errorf("IDOR probe %s %s returned %d, want 403/404", c.m, c.p, rec.Code)
		}
	}
}
