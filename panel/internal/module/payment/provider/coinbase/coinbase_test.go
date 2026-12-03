package coinbase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/shopspring/decimal"
)

const (
	testKey    = "TESTKEY"
	testSecret = "TESTSECRET"
)

func testConfig(baseURL string) Config {
	return Config{BaseURL: baseURL, APIKey: testKey, WebhookSecret: testSecret, AllowPrivateHost: true}
}

func sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// sigHeader 用 Set 写签名头：net/http 会把键规范成 X-Cc-Webhook-Signature，字面量写法 Get 读不到。
func sigHeader(sig string) http.Header {
	h := http.Header{}
	h.Set("X-CC-Webhook-Signature", sig)
	return h
}

func chargeJSON(code, amount, cur, outTradeNo string, statuses ...string) string {
	tl := make([]map[string]string, len(statuses))
	for i, s := range statuses {
		tl[i] = map[string]string{"status": s}
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{
		"id": "id-" + code, "code": code, "hosted_url": "https://commerce.example.test/charges/" + code,
		"pricing":  map[string]any{"local": map[string]string{"amount": amount, "currency": cur}},
		"metadata": map[string]string{"outTradeNo": outTradeNo},
		"timeline": tl,
	}})
	return string(b)
}

func eventBody(code string) []byte {
	b, _ := json.Marshal(map[string]any{"event": map[string]any{"id": "evt-1", "type": "charge:confirmed", "data": map[string]string{"code": code}}})
	return b
}

func TestNewRejectsBadConfig(t *testing.T) {
	for name, cfg := range map[string]Config{
		"缺 API Key":    {WebhookSecret: "s"},
		"缺 Webhook 密钥": {APIKey: "k"},
		"http 且不允许内网":  {BaseURL: "http://api.example.test", APIKey: "k", WebhookSecret: "s"},
		"地址带查询串":       {BaseURL: "https://api.example.test?x=1", APIKey: "k", WebhookSecret: "s"},
		"地址带用户信息":      {BaseURL: "https://u:p@api.example.test", APIKey: "k", WebhookSecret: "s"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s：期望报错", name)
		}
	}
	p, err := New(Config{APIKey: "k", WebhookSecret: "s"})
	if err != nil || p.base != DefaultBaseURL {
		t.Fatalf("留空应用官方地址，实际 %v %v", p, err)
	}
}

func TestCreatePayment(t *testing.T) {
	var gotKey, gotVer, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotVer, gotPath = r.Header.Get("X-CC-Api-Key"), r.Header.Get("X-CC-Version"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated) // 真实接口建 charge 回 201
		_, _ = w.Write([]byte(chargeJSON("ABC123", "10.30", "CNY", "PD1")))
	}))
	defer srv.Close()
	p, _ := New(testConfig(srv.URL))
	resp, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "PD1", Amount: decimal.RequireFromString("10.30"), Subject: "套餐", ReturnURL: "https://site.example.test/#orders"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.RedirectURL != "https://commerce.example.test/charges/ABC123" || resp.ProviderRef != "ABC123" || resp.HTTPMethod != http.MethodGet {
		t.Fatalf("响应不对: %+v", resp)
	}
	if gotKey != testKey || gotVer != "2018-03-22" || gotPath != "/charges" {
		t.Fatalf("请求头或路径不对: %q %q %q", gotKey, gotVer, gotPath)
	}
	local := gotBody["local_price"].(map[string]any)
	if local["amount"] != "10.30" || local["currency"] != "CNY" || gotBody["pricing_type"] != "fixed_price" {
		t.Fatalf("价格字段不对: %+v", gotBody)
	}
	if gotBody["metadata"].(map[string]any)["outTradeNo"] != "PD1" || gotBody["redirect_url"] != "https://site.example.test/#orders" {
		t.Fatalf("metadata 或回跳地址不对: %+v", gotBody)
	}
}

func TestCreatePaymentRejectsMismatchedOrBadResponse(t *testing.T) {
	cases := map[string]string{
		"金额被改":      chargeJSON("ABC", "9.99", "CNY", "PD1"),
		"币种被改":      chargeJSON("ABC", "10.30", "USD", "PD1"),
		"code 非法":   chargeJSON("a/b", "10.30", "CNY", "PD1"),
		"不是合法 JSON": `not json`,
	}
	for name, body := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		p, _ := New(testConfig(srv.URL))
		_, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "PD1", Amount: decimal.RequireFromString("10.30")})
		srv.Close()
		if err == nil {
			t.Errorf("%s：期望报错", name)
		}
	}
	p, _ := New(testConfig("http://127.0.0.1:1"))
	if _, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "PD1", Amount: decimal.Zero}); err == nil {
		t.Error("金额为 0 应拒绝")
	}
}

func TestCreatePaymentErrorsDoNotLeakKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()
	p, _ := New(testConfig(srv.URL))
	_, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "PD1", Amount: decimal.RequireFromString("1")})
	if err == nil || strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("错误应带状态码且不含密钥: %v", err)
	}
}

func TestParseNotificationCompleted(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(chargeJSON("ABC123", "10.30", "CNY", "PD1", "NEW", "PENDING", "COMPLETED")))
	}))
	defer srv.Close()
	p, _ := New(testConfig(srv.URL))
	body := eventBody("ABC123")
	n, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(body, testSecret)), Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if !n.SignatureVerified || n.Status != provider.StatusSucceeded || n.OutTradeNo != "PD1" || n.PaymentRef != "ABC123" || n.EventID != "ABC123:COMPLETED" {
		t.Fatalf("通知不对: %+v", n)
	}
	if !n.Amount.Equal(decimal.RequireFromString("10.30")) || gotPath != "/charges/ABC123" {
		t.Fatalf("金额或回查路径不对: %v %s", n.Amount, gotPath)
	}
	for k, v := range n.Raw {
		if strings.Contains(v, testKey) || strings.Contains(v, testSecret) || k == "signature" {
			t.Errorf("Raw 里不该有密钥或签名: %s=%s", k, v)
		}
	}
}

// 与 Xboard 的关键差别：带签名的 charge:created / charge:pending 事件不能当成已付款，状态以回查的时间线为准。
func TestParseNotificationOnlyCompletedCountsAsPaid(t *testing.T) {
	cases := map[string]struct {
		statuses []string
		want     provider.Status
		last     string
	}{
		"刚创建（Xboard 会当成已付）": {[]string{"NEW"}, provider.StatusPending, "NEW"},
		"链上待确认":             {[]string{"NEW", "PENDING"}, provider.StatusPending, "PENDING"},
		"少付或迟付（未解决）":        {[]string{"NEW", "PENDING", "UNRESOLVED"}, provider.StatusPending, "UNRESOLVED"},
		"人工处理过":             {[]string{"NEW", "UNRESOLVED", "RESOLVED"}, provider.StatusPending, "RESOLVED"},
		"过期":                {[]string{"NEW", "EXPIRED"}, provider.StatusFailed, "EXPIRED"},
		"取消":                {[]string{"NEW", "CANCELED"}, provider.StatusFailed, "CANCELED"},
		"没有时间线":             {nil, provider.StatusPending, ""},
	}
	for name, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(chargeJSON("ABC123", "10.30", "CNY", "PD1", c.statuses...)))
		}))
		p, _ := New(testConfig(srv.URL))
		body := eventBody("ABC123")
		n, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(body, testSecret)), Body: body})
		srv.Close()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if n.Status != c.want || n.EventID != "ABC123:"+c.last {
			t.Errorf("%s: 状态 %s 事件号 %s，期望 %s %s", name, n.Status, n.EventID, c.want, "ABC123:"+c.last)
		}
	}
}

func TestParseNotificationRejectsBadSignatureWithoutCallingOut(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer srv.Close()
	p, _ := New(testConfig(srv.URL))
	body := eventBody("ABC123")
	for name, hdr := range map[string]http.Header{
		"没有签名头":  {},
		"签名错":    sigHeader(sign(body, "other-secret")),
		"不是 hex": sigHeader("zzzz"),
		"空":      sigHeader(""),
		"篡改了体":   sigHeader(sign(append([]byte(nil), append(body, ' ')...), testSecret)),
	} {
		n, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: hdr, Body: body})
		if err != nil || n.SignatureVerified {
			t.Errorf("%s: 应返回未验签，实际 %+v %v", name, n, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("验签失败不该去回查")
	}
}

func TestParseNotificationRejectsInconsistentCharge(t *testing.T) {
	cases := map[string]string{
		"回查的 code 不一致": chargeJSON("OTHER", "10.30", "CNY", "PD1", "COMPLETED"),
		"缺 outTradeNo": chargeJSON("ABC123", "10.30", "CNY", "", "COMPLETED"),
		"币种不是 CNY":     chargeJSON("ABC123", "10.30", "USD", "PD1", "COMPLETED"),
		"金额非法":         chargeJSON("ABC123", "abc", "CNY", "PD1", "COMPLETED"),
	}
	for name, resp := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(resp)) }))
		p, _ := New(testConfig(srv.URL))
		body := eventBody("ABC123")
		_, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(body, testSecret)), Body: body})
		srv.Close()
		if err == nil {
			t.Errorf("%s：期望报错", name)
		}
	}
}

func TestParseNotificationInputValidation(t *testing.T) {
	p, _ := New(testConfig("http://127.0.0.1:1"))
	if _, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodGet}); err == nil {
		t.Error("GET 应拒绝")
	}
	bad := []byte(`{"event":{"data":{"code":"a/../b"}}}`)
	if _, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(bad, testSecret)), Body: bad}); err == nil {
		t.Error("非法 charge code 应拒绝（防路径穿越）")
	}
	notJSON := []byte(`nope`)
	if _, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(notJSON, testSecret)), Body: notJSON}); err == nil {
		t.Error("签名对但不是 JSON 应报错")
	}
}

func TestNotificationAck(t *testing.T) {
	p, _ := New(testConfig("http://127.0.0.1:1"))
	if a := p.NotificationAck(provider.AckInput{SignatureValid: true}); a.HTTPStatus != http.StatusOK {
		t.Errorf("成功应 200，实际 %d", a.HTTPStatus)
	}
	if a := p.NotificationAck(provider.AckInput{SignatureValid: false}); a.HTTPStatus != http.StatusUnauthorized {
		t.Errorf("验签失败应 401，实际 %d", a.HTTPStatus)
	}
	if a := p.NotificationAck(provider.AckInput{SignatureValid: true, HandlerError: errors.New("x")}); a.HTTPStatus != http.StatusInternalServerError {
		t.Errorf("业务失败应 500（让渠道重发），实际 %d", a.HTTPStatus)
	}
}

func TestQueryPaymentNotSupported(t *testing.T) {
	p, _ := New(testConfig("http://127.0.0.1:1"))
	if _, err := p.QueryPayment(context.Background(), "PD1"); !errors.Is(err, provider.ErrNotSupported) {
		t.Fatalf("应返回 ErrNotSupported，实际 %v", err)
	}
}

func TestQueryHonoursPrivateHostGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(chargeJSON("ABC123", "10.30", "CNY", "PD1", "COMPLETED")))
	}))
	defer srv.Close()
	// 生产口径：不允许内网地址时，指向本机的接口地址在构造时（http）或拨号时被拒
	if _, err := New(Config{BaseURL: srv.URL, APIKey: "k", WebhookSecret: "s"}); err == nil {
		t.Fatal("http 且不允许内网应在构造时拒绝")
	}
	httpsLoop := strings.Replace(srv.URL, "http://", "https://", 1)
	p, err := New(Config{BaseURL: httpsLoop, APIKey: "k", WebhookSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	body := eventBody("ABC123")
	if _, err := p.ParseNotification(context.Background(), provider.Inbound{Method: http.MethodPost, Header: sigHeader(sign(body, "s")), Body: body}); err == nil {
		t.Fatal("回查地址是内网，应在拨号层被拦")
	}
}
