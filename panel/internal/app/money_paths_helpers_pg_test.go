package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/payment/provider/epay"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

// 钱的真实路径（money_paths_*）共用的夹具：账号经 identity 建、经真登录接口拿令牌；套餐与渠道用 SQL 写（同 order 的测试），
// 渠道凭据用本栈的封存密钥封；易支付的查单打到本地假网关，回调按易支付规则签名后经真路由推进来。只用虚构数据。

// testEpayPID、testEpayKey 是测试易支付渠道的商户号与密钥（虚构）。
const (
	testEpayPID = "1001"
	testEpayKey = "epay-test-key"
	testPass    = "money-path-pass-1"
)

// 假易支付查单网关的模式。
const (
	gwUnpaid int32 = iota // 查得到、未付
	gwPaid                // 查得到、已付（金额 gwMoney）
	gwHang                // 卡住不回（直到请求被取消或 20 秒）
)

// fakeGateway 是本地假易支付：只实现查单（api.php?act=order），记查了几次。
type fakeGateway struct {
	srv     *httptest.Server
	mode    atomic.Int32
	money   atomic.Value // string，已付时回的金额
	queries atomic.Int32
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{}
	g.money.Store("10.00")
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.queries.Add(1)
		if g.mode.Load() == gwHang {
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			return
		}
		otn := r.URL.Query().Get("out_trade_no")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 1, "trade_no": "EP-" + otn, "out_trade_no": otn,
			"type": "alipay", "money": g.money.Load(), "status": int(g.mode.Load()),
		})
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func randHex(n int) string {
	b := make([]byte, n/2)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// exec 执行一条 SQL，失败即终止。
func (s *stack) exec(q string, args ...any) {
	s.t.Helper()
	if err := s.db.Conn(context.Background()).Exec(q, args...).Error; err != nil {
		s.t.Fatalf("exec %q: %v", q, err)
	}
}

// scan 取一行写进 dest。
func (s *stack) scan(q string, args []any, dest ...any) {
	s.t.Helper()
	if err := s.db.Conn(context.Background()).Raw(q, args...).Row().Scan(dest...); err != nil {
		s.t.Fatalf("scan %q: %v", q, err)
	}
}

func (s *stack) count(q string, args ...any) int64 {
	s.t.Helper()
	var n int64
	s.scan(q, args, &n)
	return n
}

// user 经 identity 建一个有口令的账号，经用户端真登录接口拿令牌。
func (s *stack) user() (uuid.UUID, string) {
	s.t.Helper()
	u, err := s.svc.identity.CreateUser(context.Background(), "mp-"+randHex(12)+"@example.test", testPass)
	if err != nil {
		s.t.Fatal(err)
	}
	return u.ID, s.login(s.pub, u.Email)
}

// admin 建账号、授管理员，经后台真登录接口拿令牌。
func (s *stack) admin() (uuid.UUID, string) {
	s.t.Helper()
	ctx := context.Background()
	u, err := s.svc.identity.CreateUser(ctx, "mp-admin-"+randHex(8)+"@example.test", testPass)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := s.svc.auth.GrantAdmin(ctx, u.ID); err != nil {
		s.t.Fatal(err)
	}
	return u.ID, s.login(s.adm, u.Email)
}

// do 在引擎上跑一次请求，回状态码与正文。
func (s *stack) do(eng *gin.Engine, method, path, body string, hdr map[string]string) (int, string) {
	s.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Real-IP", "198.51.100.7")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (s *stack) login(eng *gin.Engine, email string) string {
	s.t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": testPass})
	code, resp := s.do(eng, http.MethodPost, "/v1/auth/login", string(body), nil)
	if code != http.StatusOK {
		s.t.Fatalf("登录 %d %s", code, resp)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(resp), &tok); err != nil || tok.AccessToken == "" {
		s.t.Fatalf("登录响应 %s %v", resp, err)
	}
	return tok.AccessToken
}

// api 带令牌调一次接口；写请求（POST、PUT）自动带一个新的 Idempotency-Key。
func (s *stack) api(eng *gin.Engine, token, method, path, body string) (int, string) {
	s.t.Helper()
	hdr := map[string]string{"Authorization": "Bearer " + token}
	if method == http.MethodPost || method == http.MethodPut {
		hdr["Idempotency-Key"] = uuid.NewString()
	}
	return s.do(eng, method, path, body, hdr)
}

// decode 解析 JSON 响应，失败即终止。
func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("响应不是预期的 JSON：%s %v", body, err)
	}
	return v
}

// plan 用 SQL 建一个在售的月付订阅套餐（同 order 测试的 mkPlan），回套餐与价格 id。
func (s *stack) plan(unitCents int64) (planID, priceID uuid.UUID) {
	s.t.Helper()
	var versionID uuid.UUID
	s.scan(`INSERT INTO plans (code, name, kind) VALUES (?, ?, 'subscription') RETURNING id`,
		[]any{"mp-" + randHex(12), "测试套餐-" + randHex(4)}, &planID)
	s.scan(`INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 1, 3) RETURNING id`, []any{planID}, &versionID)
	s.exec(`INSERT INTO quota_definitions (plan_version_id, metric, period, limit_value) VALUES (?, 'traffic.bytes', 'cycle', ?)`,
		versionID, int64(100)<<30)
	s.exec(`UPDATE plan_versions SET status = 'published', frozen_at = now() WHERE id = ?`, versionID)
	s.exec(`UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, versionID, planID)
	s.scan(`INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'subscription', ?, 'month', 1) RETURNING id`,
		[]any{planID, money.FromCents(unitCents)}, &priceID)
	return planID, priceID
}

// epayProvider 插一条指向 baseURL 的易支付渠道，凭据用本栈的封存密钥封（AAD 同 payment）；回渠道代码。
func (s *stack) epayProvider(baseURL string) string {
	s.t.Helper()
	code := "epay-" + randHex(8)
	id := uuid.Must(uuid.NewV7())
	plain, _ := json.Marshal(map[string]string{"merchant_id": testEpayPID, "key": testEpayKey})
	sealed, err := s.svc.sealer.Seal(plain, []byte("payment_provider:"+id.String()))
	if err != nil {
		s.t.Fatal(err)
	}
	s.exec(`
INSERT INTO payment_providers (id, code, adapter, display_name, credentials_sealed, base_url, methods, default_method,
                               allow_private_host, min_amount, enabled, accepting_new)
VALUES (?, ?, 'epay', '易支付测试', ?, ?, '["alipay"]'::jsonb, 'alipay', true, 0.01, true, true)`,
		id, code, sealed, baseURL)
	return code
}

// buyAndPay 用户端下单（真接口）并发起易支付（真接口），回订单 id 与商户单号。
func (s *stack) buyAndPay(token string, planID, priceID uuid.UUID, code string) (orderID uuid.UUID, outTradeNo string) {
	s.t.Helper()
	st, body := s.api(s.pub, token, http.MethodPost, "/v1/orders",
		`{"plan_id":"`+planID.String()+`","price_id":"`+priceID.String()+`","new_copy":true,"label":"测试-`+randHex(6)+`"}`)
	if st != http.StatusCreated && st != http.StatusOK {
		s.t.Fatalf("下单 %d %s", st, body)
	}
	created := decode[struct {
		OrderID string `json:"order_id"`
	}](s.t, body)
	orderID = uuid.MustParse(created.OrderID)
	st, body = s.api(s.pub, token, http.MethodPost, "/v1/orders/"+created.OrderID+"/pay", `{"provider":"`+code+`"}`)
	if st != http.StatusCreated {
		s.t.Fatalf("发起支付 %d %s", st, body)
	}
	s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ? ORDER BY created_at DESC LIMIT 1`, []any{orderID}, &outTradeNo)
	return orderID, outTradeNo
}

// epayCallback 按易支付规则签一笔成功回调，经真路由 GET /v1/webhooks/payments/<渠道> 推进来，回状态码与正文。
func (s *stack) epayCallback(code, tradeNo, outTradeNo string, cents int64) (int, string) {
	s.t.Helper()
	return s.do(s.pub, http.MethodGet, epayCallbackPath(code, tradeNo, outTradeNo, cents), "", nil)
}

// epayCallbackPath 是一笔按易支付规则签好的成功回调的路径与查询串。
func epayCallbackPath(code, tradeNo, outTradeNo string, cents int64) string {
	params := map[string]string{
		"pid": testEpayPID, "trade_no": tradeNo, "out_trade_no": outTradeNo, "type": "alipay",
		"name": "测试订单", "money": money.FormatProvider(money.FromCents(cents)), "trade_status": "TRADE_SUCCESS",
	}
	params["sign"] = epay.Sign(params, testEpayKey)
	params["sign_type"] = "MD5"
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	return "/v1/webhooks/payments/" + code + "?" + q.Encode()
}

// asAdmin 是以该管理员身份直接调 service 用的 ctx（设置 Telegram 管理员群组这类不走 HTTP 的前置）。
func asAdmin(id uuid.UUID) context.Context {
	ctx := authn.With(context.Background(), authn.Principal{UserID: id, SessionID: "s-admin", Audience: authn.AudienceAdmin})
	return reqid.With(ctx, reqid.New())
}

// assertLedgerBalanced 核对每个科目的余额缓存等于分录合计（同 order、payment 的测试），且每笔交易借贷相等。
func (s *stack) assertLedgerBalanced() {
	s.t.Helper()
	var bad string
	s.scan(`
SELECT COALESCE(string_agg(d.id, ','), '') FROM (
  SELECT a.id::text AS id
  FROM ledger_accounts a
  LEFT JOIN ledger_entries e ON e.account_id = a.id
  GROUP BY a.id, a.account_type, a.balance
  HAVING a.balance <> (
    CASE WHEN a.account_type IN ('channel_cash', 'platform_fee_expense', 'platform_promo_expense', 'suspense') THEN
      COALESCE(SUM(CASE WHEN e.direction = 'debit' THEN e.amount ELSE 0 END), 0)
      - COALESCE(SUM(CASE WHEN e.direction = 'credit' THEN e.amount ELSE 0 END), 0)
    ELSE
      COALESCE(SUM(CASE WHEN e.direction = 'credit' THEN e.amount ELSE 0 END), 0)
      - COALESCE(SUM(CASE WHEN e.direction = 'debit' THEN e.amount ELSE 0 END), 0)
    END
  )
) d`, nil, &bad)
	if strings.TrimSpace(bad) != "" {
		s.t.Fatalf("科目余额缓存与分录合计不一致: %s", bad)
	}
	if n := s.count(`
SELECT count(*) FROM (
  SELECT transaction_id FROM ledger_entries GROUP BY transaction_id
  HAVING SUM(CASE WHEN direction = 'debit' THEN amount ELSE -amount END) <> 0
) x`); n != 0 {
		s.t.Fatalf("%d 笔交易借贷不平", n)
	}
}
