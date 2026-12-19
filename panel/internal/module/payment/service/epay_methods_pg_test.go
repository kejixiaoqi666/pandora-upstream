package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/aegispanel/aegis/internal/module/payment/provider/epay"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// 易支付里支付宝与微信支付是同一个渠道下的两种方式（type=alipay / wxpay）：
// 用真的易支付适配器（不是替身）走完 建渠道 → 用户选方式 → 生成收银台地址 → 渠道回调 → 入账，
// 两种方式各一遍。适配器只是拼地址与验签，不联网，所以不需要真网关。

const (
	epayTestPid = "1001"
	epayTestKey = "epay-test-merchant-key"
)

// mkEpay 建一个真的易支付渠道（支付宝 + 微信，默认支付宝）并打开收新单。
func (e *env) mkEpay(t *testing.T, ctx context.Context) string {
	t.Helper()
	code := "epay-" + uuid.New().String()[:8]
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code:    code,
		Adapter: AdapterEpay,
		ProviderSettings: ProviderSettings{
			DisplayName:   "易支付",
			BaseURL:       "https://pay.example.test",
			Methods:       []string{"alipay", "wxpay"},
			DefaultMethod: "alipay",
			MerchantID:    epayTestPid,
			Key:           epayTestKey,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE payment_providers SET accepting_new = true WHERE code = ?`, code); err != nil {
		t.Fatal(err)
	}
	return code
}

// signedNotify 按易支付规则造一条渠道回调（GET，参数在查询串里）。
func signedNotify(outTradeNo, tradeNo, method, money, status string) provider.Inbound {
	params := map[string]string{
		"pid": epayTestPid, "trade_no": tradeNo, "out_trade_no": outTradeNo,
		"type": method, "name": "测试订单", "money": money, "trade_status": status,
	}
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	q.Set("sign", epay.Sign(params, epayTestKey))
	q.Set("sign_type", "MD5")
	return provider.Inbound{Method: http.MethodGet, Query: q}
}

func TestEpayAlipayAndWechatEndToEnd(t *testing.T) {
	for _, method := range []string{"alipay", "wxpay"} {
		t.Run(method, func(t *testing.T) {
			e, ctx := newEnv(t)
			user := e.mkUser(t, ctx)
			code := e.mkEpay(t, ctx)
			orderID, orderNo := e.mkOrder(t, ctx, user)

			// 用户选了这种方式下单
			in := e.intentInput(code, orderID, orderNo, user)
			in.Method = method
			res, err := e.svc.CreateIntent(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(res.RedirectURL)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			if u.Host != "pay.example.test" || u.Path != "/submit.php" {
				t.Fatalf("收银台地址不对: %s", res.RedirectURL)
			}
			if q.Get("type") != method || q.Get("pid") != epayTestPid || q.Get("money") != "9.90" || q.Get("out_trade_no") != res.OutTradeNo {
				t.Fatalf("下单参数不对（type=%q money=%q）: %s", q.Get("type"), q.Get("money"), res.RedirectURL)
			}
			// 发给渠道的签名必须能被同一把密钥验过（渠道就是这样验我们的）
			flat := map[string]string{}
			for k := range q {
				flat[k] = q.Get(k)
			}
			if !epay.VerifySign(flat, epayTestKey) {
				t.Fatal("下单地址的签名对不上")
			}
			if strings.Contains(res.RedirectURL, epayTestKey) {
				t.Fatal("收银台地址里不能出现商户密钥")
			}

			// 渠道回调：伪造的、金额被改的都不入账
			forged := signedNotify(res.OutTradeNo, "EP-"+method, method, "9.90", "TRADE_SUCCESS")
			forged.Query.Set("sign", "00000000000000000000000000000000")
			if ack, err := e.svc.HandleWebhook(ctx, code, forged); err == nil && string(ack.Body) == "success" {
				t.Fatal("签名错误的回调不能回 success")
			}
			tampered := signedNotify(res.OutTradeNo, "EP-bad-"+method, method, "0.01", "TRADE_SUCCESS")
			if ack, err := e.svc.HandleWebhook(ctx, code, tampered); err == nil && string(ack.Body) == "success" {
				t.Fatal("金额不符的回调不能回 success")
			}
			if e.settler.calls.Load() != 0 {
				t.Fatalf("伪造与篡改的回调不该触发结算，实际 %d 次", e.settler.calls.Load())
			}
			// 未付款状态（TRADE_CLOSED 等）不入账
			closed := signedNotify(res.OutTradeNo, "EP-closed-"+method, method, "9.90", "TRADE_CLOSED")
			_, _ = e.svc.HandleWebhook(ctx, code, closed)
			if e.settler.calls.Load() != 0 {
				t.Fatal("交易关闭的回调不该触发结算")
			}

			// 真回调：入账、记下用户选的方式、回纯文本 success
			good := signedNotify(res.OutTradeNo, "EP-"+method, method, "9.90", "TRADE_SUCCESS")
			ack, err := e.svc.HandleWebhook(ctx, code, good)
			if err != nil {
				t.Fatal(err)
			}
			if ack.HTTPStatus != http.StatusOK || string(ack.Body) != "success" || !strings.HasPrefix(ack.ContentType, "text/plain") {
				t.Fatalf("回执不对: %d %q %q", ack.HTTPStatus, ack.ContentType, ack.Body)
			}
			if e.settler.calls.Load() != 1 || !e.settler.last.Amount.Equal(dec("9.90")) {
				t.Fatalf("应结算 1 次 9.90，实际 %d 次 %s", e.settler.calls.Load(), e.settler.last.Amount)
			}
			var gotMethod, ref string
			if err := e.row(ctx, `SELECT method, provider_payment_id FROM payments WHERE order_id = ?`, orderID).Scan(&gotMethod, &ref); err != nil {
				t.Fatal(err)
			}
			if gotMethod != method || ref != "EP-"+method {
				t.Fatalf("收款里记的方式 %q 流水 %q，期望 %q EP-%s", gotMethod, ref, method, method)
			}

			// 渠道重发同一条：仍回 success，不重复入账
			again, err := e.svc.HandleWebhook(ctx, code, good)
			if err != nil || string(again.Body) != "success" {
				t.Fatalf("重发应回 success: %v %q", err, again.Body)
			}
			if n := e.count(t, ctx, `SELECT count(*) FROM payments WHERE order_id = ?`, orderID); n != 1 {
				t.Fatalf("重发不该多出收款，实际 %d 条", n)
			}
		})
	}
}

// 用户没选方式时取渠道默认；选了渠道没开的方式（如 qqpay）被拒绝；PaymentMethods 里两种方式都在。
func TestEpayMethodSelection(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	code := e.mkEpay(t, ctx)

	orderID, orderNo := e.mkOrder(t, ctx, user)
	res, err := e.svc.CreateIntent(ctx, e.intentInput(code, orderID, orderNo, user))
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(res.RedirectURL)
	if got := u.Query().Get("type"); got != "alipay" {
		t.Fatalf("没选方式应取默认 alipay，实际 %q", got)
	}

	orderID2, orderNo2 := e.mkOrder(t, ctx, user)
	bad := e.intentInput(code, orderID2, orderNo2, user)
	bad.Method = "qqpay"
	_, err = e.svc.CreateIntent(ctx, bad)
	if err == nil {
		t.Fatal("渠道没开的支付方式应被拒绝")
	}
	if got := errs.As(err); got.Fields["method"] == "" {
		t.Fatalf("应标在 method 字段: %v", err)
	}

	methods, err := e.svc.PaymentMethods(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range methods {
		if m.Provider == code {
			seen[m.Method] = true
		}
	}
	if !seen["alipay"] || !seen["wxpay"] || len(seen) != 2 {
		t.Fatalf("用户端可选方式应正好是支付宝与微信: %v", seen)
	}
}

// 支付类型自由填写：接 GMPay 这类自建 USDT 网关时，类型是 usdt.binance、usdt.polygon 这样的「币.链」选择器。
// 渠道、下单地址、回调入账、收款记录里的方式串都要认得带点号的类型（迁移 00105 放宽了库里的约束）。
func TestEpayFreeFormMethods(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	code := "epay-" + uuid.New().String()[:8]
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code:    code,
		Adapter: AdapterEpay,
		ProviderSettings: ProviderSettings{
			DisplayName: "USDT 收款", BaseURL: "https://gm.example.test",
			Methods: []string{"usdt.binance", "usdt.polygon"}, DefaultMethod: "usdt.binance",
			MerchantID: epayTestPid, Key: epayTestKey,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE payment_providers SET accepting_new = true WHERE code = ?`, code); err != nil {
		t.Fatal(err)
	}
	// 链上 USDT 由服务端替用户打开 submit.php 取付款信息：用一个假网关接住
	var gotType string
	mux := http.NewServeMux()
	mux.HandleFunc("/submit.php", func(w http.ResponseWriter, r *http.Request) {
		gotType = r.URL.Query().Get("type")
		http.Redirect(w, r, "/pay/checkout-counter/T1", http.StatusFound)
	})
	mux.HandleFunc("/pay/checkout-counter-resp/T1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status_code":200,"data":{"actual_amount":1.38,"token":"usdt","network":"polygon","receive_address":"0xabc","status":1,"expiration_time":` + strconv.FormatInt(time.Now().Add(10*time.Minute).UnixMilli(), 10) + `}}`))
	})
	gw := httptest.NewServer(mux)
	defer gw.Close()
	if err := e.exec(ctx, `UPDATE payment_providers SET base_url = ?, allow_private_host = true WHERE code = ?`, gw.URL, code); err != nil {
		t.Fatal(err)
	}
	orderID, orderNo := e.mkOrder(t, ctx, user)
	in := e.intentInput(code, orderID, orderNo, user)
	in.Method = "usdt.polygon"
	// 发布开关 release.billing.onchain 在没用过链上方式的库里种成关闭：关着时用户端看不到链上方式，也不能用它发起支付（不去碰渠道）
	listed := func() int {
		t.Helper()
		methods, err := e.svc.PaymentMethods(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, m := range methods {
			if m.Provider == code {
				n++
			}
		}
		return n
	}
	if n := listed(); n != 0 {
		t.Fatalf("开关关着时不该列出链上方式，列了 %d 个", n)
	}
	_, err := e.svc.CreateIntent(ctx, in)
	wantInvalidField(t, err, "method")
	if gotType != "" {
		t.Fatalf("开关关着时不该去渠道建单，却发了 type=%q", gotType)
	}
	// 全站关着、后台名单里有这个账号：他列得出、发得起；没登录（拿不到账号）的照旧只看全站值
	e.settings.UseAccountDirectory(activeAccounts{user})
	if err := e.exec(ctx, `INSERT INTO feature_switch_accounts (switch_code, user_id) VALUES (?, ?)`, settingssvc.SwitchReleaseOnchain, user); err != nil {
		t.Fatal(err)
	}
	e.settings.InvalidateSwitches()
	if n := listed(); n != 0 {
		t.Fatalf("没登录时只看全站值，却列了 %d 个链上方式", n)
	}
	uctx := ctx
	ctx = authn.With(ctx, authn.Principal{UserID: user, Audience: authn.AudiencePublic})
	if n := listed(); n != 2 {
		t.Fatalf("名单里的账号应列出两种链上方式，列了 %d 个", n)
	}
	ctx = uctx
	res, err := e.svc.CreateIntent(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if gotType != "usdt.polygon" {
		t.Fatalf("发给渠道的 type=%q，期望 usdt.polygon", gotType)
	}
	if res.Display == nil || res.Display.Address != "0xabc" || res.Display.Amount != "1.38" {
		t.Fatalf("应带页内付款信息: %+v", res.Display)
	}
	if res.ExpiresAt == nil || time.Until(*res.ExpiresAt) > 11*time.Minute {
		t.Fatalf("意图到期时间应收紧到渠道锁定期限: %v", res.ExpiresAt)
	}
	ack, err := e.svc.HandleWebhook(ctx, code, signedNotify(res.OutTradeNo, "EP-usdt", "usdt.polygon", "9.90", "TRADE_SUCCESS"))
	if err != nil || string(ack.Body) != "success" {
		t.Fatalf("回调应入账并回 success: %v %q", err, ack.Body)
	}
	var gotMethod string
	if err := e.row(ctx, `SELECT method FROM payments WHERE order_id = ?`, orderID).Scan(&gotMethod); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "usdt.polygon" {
		t.Fatalf("收款里记的方式 %q，期望 usdt.polygon", gotMethod)
	}
	// 没登记的类型不能下单
	in2 := e.intentInput(code, orderID, orderNo, user)
	in2.Method = "alipay"
	if _, err := e.svc.CreateIntent(ctx, in2); err == nil {
		t.Fatal("渠道没登记 alipay，不该能用它下单")
	}
}

func TestValidEpayMethod(t *testing.T) {
	for _, ok := range []string{"alipay", "wxpay", "qqpay", "usdt.binance", "usdt.polygon", "usdt_trc.tron", "a"} {
		if !ValidEpayMethod(ok) {
			t.Errorf("%q 应合法", ok)
		}
	}
	for _, bad := range []string{"", "Alipay", "usdt.", ".tron", "usdt.a.b", "1abc", "offline", "a b", "alipay,wxpay", "usdt/tron", strings.Repeat("a", 33)} {
		if ValidEpayMethod(bad) {
			t.Errorf("%q 应不合法", bad)
		}
	}
}

// activeAccounts 是 settings 账号查找的替身：列出的账号都是 active。
type activeAccounts []uuid.UUID

func (a activeAccounts) AccountByEmail(context.Context, string) (settingssvc.SwitchAccount, bool, error) {
	return settingssvc.SwitchAccount{}, false, nil
}

func (a activeAccounts) Accounts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]settingssvc.SwitchAccount, error) {
	out := map[uuid.UUID]settingssvc.SwitchAccount{}
	for _, id := range ids {
		if slices.Contains(a, id) {
			out[id] = settingssvc.SwitchAccount{UserID: id, Active: true}
		}
	}
	return out, nil
}
