package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/commission/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"
)

// fakeSvc 只实现用例用到的方法；其余走嵌入的 nil 接口，被调到会 panic。
type fakeSvc struct {
	Service
	my          service.MyCommission
	withdrawals []service.AdminWithdrawal
	gotStatuses []string
	overview    service.Overview
	gotAmount   decimal.Decimal
	gotPayout   string
	gotMethod   string
	gotConfig   service.ConfigUpdate
	gotApprove  bool
	gotReason   string
	reviewPage  service.ReviewEntryPage
	gotCursor   string
	gotLimit    int
	overrides   []service.UserOverride
	gotOverride service.OverrideInput
	gotDeleted  uuid.UUID
	gotRef      string
	gotPaidUSDT *decimal.Decimal
	gotMyUser   uuid.UUID
}

func (f *fakeSvc) MyCommission(_ context.Context, id uuid.UUID) (service.MyCommission, error) {
	f.gotMyUser = id
	return f.my, nil
}

func (f *fakeSvc) RequestWithdrawal(_ context.Context, _ uuid.UUID, amount decimal.Decimal, method, payout string) (uuid.UUID, error) {
	f.gotAmount, f.gotMethod, f.gotPayout = amount, method, payout
	return uuid.New(), nil
}

func (f *fakeSvc) TransferToBalance(_ context.Context, _ uuid.UUID, amount decimal.Decimal) (uuid.UUID, error) {
	f.gotAmount = amount
	return uuid.New(), nil
}

func (f *fakeSvc) AdminOverview(context.Context) (service.Overview, error) {
	return f.overview, nil
}

func (f *fakeSvc) AdminWithdrawals(_ context.Context, statuses []string) ([]service.AdminWithdrawal, error) {
	f.gotStatuses = statuses
	return f.withdrawals, nil
}

func (f *fakeSvc) ReviewWithdrawal(_ context.Context, _ uuid.UUID, approve bool, reason string) (string, error) {
	f.gotApprove, f.gotReason = approve, reason
	if approve {
		return service.WithdrawalApproved, nil
	}
	return service.WithdrawalRejected, nil
}

func (f *fakeSvc) SetConfig(_ context.Context, u service.ConfigUpdate) error {
	f.gotConfig = u
	return nil
}

func (f *fakeSvc) MarkWithdrawalPaid(_ context.Context, _ uuid.UUID, reference string, paidUSDT *decimal.Decimal) error {
	f.gotRef, f.gotPaidUSDT = reference, paidUSDT
	return nil
}

func (f *fakeSvc) ListOverrides(context.Context) ([]service.UserOverride, error) {
	return f.overrides, nil
}

func (f *fakeSvc) SetOverride(_ context.Context, in service.OverrideInput) (service.UserOverride, error) {
	f.gotOverride = in
	return service.UserOverride{UserID: uuid.New(), Email: in.Email, RatePercent: in.RatePercent, Scope: in.Scope, UpdatedAt: time.Now().UTC()}, nil
}

func (f *fakeSvc) DeleteOverride(_ context.Context, userID uuid.UUID) error {
	f.gotDeleted = userID
	return nil
}

func pass(c *gin.Context) { c.Next() }

// newEngine 构造挂了 public 或 admin 路由的引擎；scopes 记下每条路由挂的幂等作用域（按注册顺序）。
func newEngine(svc Service, admin bool, scopes *[]string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	aud := authn.AudiencePublic
	if admin {
		aud = authn.AudienceAdmin
	}
	p := authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: aud}
	e.Use(func(c *gin.Context) { authn.Set(c, p); c.Next() })
	kit := route.Kit{
		RequireAuth: pass,
		Idempotency: func(scope string) gin.HandlerFunc {
			if scopes != nil {
				*scopes = append(*scopes, scope)
			}
			return pass
		},
		Switch: func(string) gin.HandlerFunc { return pass },
	}
	h := New(svc)
	if admin {
		h.RegisterAdmin(e.Group("/v1"), kit)
	} else {
		h.RegisterPublic(e.Group("/v1"), kit)
	}
	return e
}

func do(e *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func routesOf(e *gin.Engine) []string {
	var out []string
	for _, r := range e.Routes() {
		out = append(out, r.Method+" "+r.Path)
	}
	sort.Strings(out)
	return out
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return env.Error.Code
}

func TestRoutes(t *testing.T) {
	var pubScopes, admScopes []string
	pub := routesOf(newEngine(&fakeSvc{}, false, &pubScopes))
	wantPub := []string{"GET /v1/me/commission", "POST /v1/me/commission/transfer", "POST /v1/me/withdrawals"}
	if strings.Join(pub, ",") != strings.Join(wantPub, ",") {
		t.Fatalf("public 路由 %v", pub)
	}
	if strings.Join(pubScopes, ",") != WithdrawalRequestScope+","+TransferScope {
		t.Fatalf("public 幂等作用域 %v", pubScopes)
	}
	adm := routesOf(newEngine(&fakeSvc{}, true, &admScopes))
	wantAdm := []string{
		"DELETE /v1/commission/overrides/:user_id",
		"GET /v1/commission/entries", "GET /v1/commission/overrides", "GET /v1/commission/overview", "GET /v1/users/:id/commission", "GET /v1/withdrawals",
		"POST /v1/commission/config", "POST /v1/commission/entries/:id/review", "POST /v1/commission/overrides",
		"POST /v1/withdrawals/:id/paid", "POST /v1/withdrawals/:id/review",
	}
	if strings.Join(adm, ",") != strings.Join(wantAdm, ",") {
		t.Fatalf("admin 路由 %v", adm)
	}
	if strings.Join(admScopes, ",") != MarkPaidScope {
		t.Fatalf("admin 幂等作用域 %v", admScopes)
	}
}

func TestMyCommissionShape(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	f := &fakeSvc{my: service.MyCommission{
		Summary: service.Summary{MinWithdraw: decimal.RequireFromString("100"), Scope: "every_order", RatePercent: 10},
		Entries: []service.EntryView{{
			Amount: decimal.RequireFromString("12.34"), Base: decimal.RequireFromString("123.45"), RateBP: 1000,
			Status: "pending", UnderReview: true, FrozenUntil: now, CreatedAt: now, OrderNo: "N1", From: "al***@x.test",
		}},
		Withdrawals: []service.WithdrawalView{{
			ID: uuid.New(), Amount: decimal.RequireFromString("10"), Status: "paid", Method: "usdt_trc20",
			TxHash: strings.Repeat("ab", 32), RequestedAt: now,
		}},
		Transfers: []service.TransferView{},
	}}
	w := do(newEngine(f, false, nil), http.MethodGet, "/v1/me/commission", "")
	if w.Code != http.StatusOK {
		t.Fatalf("状态 %d %s", w.Code, w.Body)
	}
	var resp struct {
		Summary     map[string]any   `json:"summary"`
		Entries     []map[string]any `json:"entries"`
		Withdrawals []map[string]any `json:"withdrawals"`
		Transfers   json.RawMessage  `json:"transfers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Summary["min_withdraw"] != float64(10000) || resp.Summary["scope"] != "every_order" {
		t.Fatalf("summary %v", resp.Summary)
	}
	if resp.Entries[0]["amount"] != float64(1234) || resp.Entries[0]["base"] != float64(12345) || resp.Entries[0]["rate_percent"] != float64(10) {
		t.Fatalf("entry %v", resp.Entries[0])
	}
	if resp.Entries[0]["under_review"] != true {
		t.Fatalf("under_review 应为 true: %v", resp.Entries[0])
	}
	if len(resp.Withdrawals) != 1 || resp.Withdrawals[0]["tx_hash"] != strings.Repeat("ab", 32) {
		t.Fatalf("withdrawal tx_hash 不对: %v", resp.Withdrawals)
	}
	if string(resp.Transfers) != "[]" {
		t.Fatalf("空列表应为 []：%s", resp.Transfers)
	}
}

func TestRequestWithdrawal(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, false, nil)
	w := do(e, http.MethodPost, "/v1/me/withdrawals", `{"amount":0,"method":"alipay","payout_detail":"alipay"}`)
	if w.Code != http.StatusUnprocessableEntity || errCode(t, w) != "validation_failed" {
		t.Fatalf("金额 0：%d %s", w.Code, w.Body)
	}
	w = do(e, http.MethodPost, "/v1/me/withdrawals", `{"amount":1234,"payout_detail":"alipay a@b.test"}`)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"method"`) {
		t.Fatalf("缺提现方式：%d %s", w.Code, w.Body)
	}
	w = do(e, http.MethodPost, "/v1/me/withdrawals", `{"amount":1234,"method":" alipay ","payout_detail":"alipay a@b.test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("状态 %d %s", w.Code, w.Body)
	}
	if !f.gotAmount.Equal(decimal.RequireFromString("12.34")) || f.gotMethod != "alipay" || f.gotPayout != "alipay a@b.test" {
		t.Fatalf("收到 %s %q %q", f.gotAmount, f.gotMethod, f.gotPayout)
	}
}

func TestTransfer(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, false, nil)
	if w := do(e, http.MethodPost, "/v1/me/commission/transfer", `{"amount":-1}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("负数：%d", w.Code)
	}
	w := do(e, http.MethodPost, "/v1/me/commission/transfer", `{"amount":500}`)
	var resp struct {
		LedgerTxnID string `json:"ledger_txn_id"`
		Amount      int64  `json:"amount"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || resp.Amount != 500 || resp.LedgerTxnID == "" || !f.gotAmount.Equal(decimal.RequireFromString("5")) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestReviewWithdrawal(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true, nil)
	id := uuid.New().String()
	if w := do(e, http.MethodPost, "/v1/withdrawals/"+id+"/review", `{"action":"maybe"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 action：%d", w.Code)
	}
	if w := do(e, http.MethodPost, "/v1/withdrawals/not-a-uuid/review", `{"action":"approve"}`); w.Code != http.StatusNotFound {
		t.Fatalf("非 UUID：%d", w.Code)
	}
	w := do(e, http.MethodPost, "/v1/withdrawals/"+id+"/review", `{"action":"reject","reason":"信息不全"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"rejected"`) || f.gotApprove || f.gotReason != "信息不全" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestSetConfigOnlyGivenFields(t *testing.T) {
	f := &fakeSvc{}
	w := do(newEngine(f, true, nil), http.MethodPost, "/v1/commission/config", `{"min_withdraw":5000}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	u := f.gotConfig
	if u.MinWithdraw == nil || !u.MinWithdraw.Equal(decimal.RequireFromString("50")) || u.RatePercent != nil || u.FreezeDays != nil || u.Scope != nil {
		t.Fatalf("config %+v", u)
	}
}

func TestListWithdrawalsShape(t *testing.T) {
	f := &fakeSvc{withdrawals: []service.AdminWithdrawal{{
		ID: uuid.New(), UserID: uuid.New(), Email: "a@b.test", Amount: decimal.RequireFromString("30"),
		Status: "requested", PayoutDetail: "alipay", RequestedAt: time.Now().UTC(),
		EarnedTotal: decimal.RequireFromString("50.5"),
	}}}
	w := do(newEngine(f, true, nil), http.MethodGet, "/v1/withdrawals", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var resp struct {
		Withdrawals []map[string]any `json:"withdrawals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	row := resp.Withdrawals[0]
	if row["amount"] != float64(3000) || row["earned_total"] != float64(5050) || row["completed_at"] != nil || row["payout_detail"] != "alipay" {
		t.Fatalf("row %v", row)
	}
	if _, ok := row["completed_at"]; !ok {
		t.Fatal("completed_at 字段应输出为 null")
	}
	if f.gotStatuses != nil {
		t.Fatalf("不带 status 不应筛状态: %v", f.gotStatuses)
	}
}

// status 逗号分隔多个状态（去空白、丢空段），原样交给 service 校验。
func TestListWithdrawalsStatusList(t *testing.T) {
	f := &fakeSvc{}
	w := do(newEngine(f, true, nil), http.MethodGet, "/v1/withdrawals?status=requested,%20approved,", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(f.gotStatuses) != 2 || f.gotStatuses[0] != "requested" || f.gotStatuses[1] != "approved" {
		t.Fatalf("statuses %v", f.gotStatuses)
	}
}

// 概览：金额为全站合计（分）。
func TestOverviewShape(t *testing.T) {
	f := &fakeSvc{overview: service.Overview{
		Pending: decimal.RequireFromString("20"), Entries: 3, NeedReview: 1,
		MinWithdraw: decimal.RequireFromString("100"), Scope: "every_order",
	}}
	w := do(newEngine(f, true, nil), http.MethodGet, "/v1/commission/overview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var resp struct {
		Pending    int64 `json:"pending"`
		NeedReview int64 `json:"need_review"`
		Entries    int64 `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Pending != 2000 || resp.NeedReview != 1 || resp.Entries != 3 {
		t.Fatalf("概览 %s", w.Body)
	}
}
