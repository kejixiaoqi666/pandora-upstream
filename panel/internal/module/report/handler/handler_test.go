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

	"github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"
)

type fakeSvc struct {
	Service

	overview        service.Overview
	overviewErr     error
	revenueSeries   service.RevenueSeries
	revenueErr      error
	lastRevenueDays int

	adjustments    []service.Adjustment
	adjustmentsErr error

	createOut  service.Adjustment
	createErr  error
	lastCreate service.CreateAdjustmentInput

	reverseOut        service.Adjustment
	reverseErr        error
	lastReverseID     uuid.UUID
	lastReverseReason string

	nodeTraffic service.NodeTraffic
	userTraffic service.UserTraffic
	siteTraffic service.SiteTraffic
	trafficErr  error
	lastTraffic service.TrafficQuery

	backlog service.NotificationBacklog
	tasks   service.Tasks
	setup   service.SetupChecklist
	system  service.SystemStatus

	activityPts []service.ActivityPoint
	sales       service.SalesInsight
	sources     service.SourceReport
	renewals    service.RenewalCohorts
	activityErr error
	lastDays    int

	userTrafficCalled bool

	lastAck string
	ackErr  error
}

func (f *fakeSvc) Overview(context.Context) (service.Overview, error) {
	return f.overview, f.overviewErr
}

func (f *fakeSvc) RevenueTimeseries(_ context.Context, days int) (service.RevenueSeries, error) {
	f.lastRevenueDays = days
	return f.revenueSeries, f.revenueErr
}

func (f *fakeSvc) ListAdjustments(_ context.Context) ([]service.Adjustment, error) {
	return f.adjustments, f.adjustmentsErr
}

func (f *fakeSvc) CreateAdjustment(_ context.Context, in service.CreateAdjustmentInput) (service.Adjustment, error) {
	f.lastCreate = in
	return f.createOut, f.createErr
}

func (f *fakeSvc) ReverseAdjustment(_ context.Context, id uuid.UUID, reason string) (service.Adjustment, error) {
	f.lastReverseID, f.lastReverseReason = id, reason
	return f.reverseOut, f.reverseErr
}

func (f *fakeSvc) NodeTraffic(_ context.Context, q service.TrafficQuery) (service.NodeTraffic, error) {
	f.lastTraffic = q
	return f.nodeTraffic, f.trafficErr
}

func (f *fakeSvc) SiteTraffic(_ context.Context, q service.TrafficQuery) (service.SiteTraffic, error) {
	f.lastTraffic = q
	return f.siteTraffic, f.trafficErr
}

func (f *fakeSvc) UserTraffic(_ context.Context, q service.TrafficQuery) (service.UserTraffic, error) {
	f.userTrafficCalled = true
	f.lastTraffic = q
	return f.userTraffic, f.trafficErr
}

func (f *fakeSvc) NotificationBacklog(context.Context) (service.NotificationBacklog, error) {
	return f.backlog, nil
}

func (f *fakeSvc) Tasks(context.Context) (service.Tasks, error) {
	return f.tasks, nil
}

func (f *fakeSvc) AckIntegrity(_ context.Context, code string) error {
	f.lastAck = "ack " + code
	return f.ackErr
}

func (f *fakeSvc) UnackIntegrity(_ context.Context, code string) error {
	f.lastAck = "unack " + code
	return f.ackErr
}

// 巡检确认：POST 确认、DELETE 取消，成功 204；service 的错误照原样回信封
func TestIntegrityAckRoutes(t *testing.T) {
	f := &fakeSvc{}
	e := newAdminEngine(f, nil, nil)
	if w := do(e, http.MethodPost, "/v1/dashboard/integrity/server_offline_long/ack", ""); w.Code != http.StatusNoContent || f.lastAck != "ack server_offline_long" {
		t.Fatalf("确认 status=%d call=%q", w.Code, f.lastAck)
	}
	if w := do(e, http.MethodDelete, "/v1/dashboard/integrity/server_offline_long/ack", ""); w.Code != http.StatusNoContent || f.lastAck != "unack server_offline_long" {
		t.Fatalf("取消 status=%d call=%q", w.Code, f.lastAck)
	}
	f.ackErr = errs.Newf(errs.Conflict, "这一项现在没有违例，不用确认")
	if w := do(e, http.MethodPost, "/v1/dashboard/integrity/ledger_drift/ack", ""); w.Code != http.StatusConflict {
		t.Fatalf("没有违例应回 409，实际 %d %s", w.Code, w.Body)
	}
}

func (f *fakeSvc) SystemStatus(context.Context) (service.SystemStatus, error) {
	return f.system, nil
}

func (f *fakeSvc) TableSizes(context.Context) ([]service.TableSize, error) {
	return []service.TableSize{{Name: "node_metrics", Bytes: 104857600}}, nil
}

// 各表占用：数组形状，名字与字节数（后台「设置 › 数据保留」按表名求和）。
func TestTableSizesShape(t *testing.T) {
	e := newAdminEngine(&fakeSvc{}, nil, nil)
	w := do(e, http.MethodGet, "/v1/system/table-sizes", "")
	if w.Code != http.StatusOK || w.Body.String() != `{"tables":[{"name":"node_metrics","bytes":104857600}]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func (f *fakeSvc) ActivityTimeseries(_ context.Context, days int) ([]service.ActivityPoint, error) {
	f.lastDays = days
	return f.activityPts, f.activityErr
}

func (f *fakeSvc) SalesInsight(_ context.Context, days int) (service.SalesInsight, error) {
	f.lastDays = days
	return f.sales, nil
}

func (f *fakeSvc) SignupSources(_ context.Context, days int, _ string) (service.SourceReport, error) {
	f.lastDays = days
	return f.sources, nil
}

func (f *fakeSvc) RenewalCohorts(context.Context) (service.RenewalCohorts, error) {
	return f.renewals, nil
}

type kitHooks struct {
	idempotencyScope string
}

func pass(c *gin.Context) { c.Next() }

func newAdminEngine(svc Service, p *authn.Principal, hooks *kitHooks) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	if p != nil {
		e.Use(func(c *gin.Context) { authn.Set(c, *p); c.Next() })
	}
	var h kitHooks
	if hooks != nil {
		h = *hooks
	}
	rec := hooks
	if rec == nil {
		rec = &h
	}
	kit := route.Kit{
		RequireAuth: pass,
		Idempotency: func(scope string) gin.HandlerFunc {
			return func(c *gin.Context) {
				rec.idempotencyScope = scope
				c.Next()
			}
		},
		Switch: func(string) gin.HandlerFunc { return pass },
	}
	New(svc).RegisterAdmin(e.Group("/v1"), kit)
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

func TestPostRoutesIdempotency(t *testing.T) {
	f := &fakeSvc{createOut: sampleAdjustment()}
	var hooks kitHooks
	p := &authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: authn.AudienceAdmin}
	e := newAdminEngine(f, p, &hooks)

	body := `{"amount":1,"reason":"补录线下收款测试"}`
	w := do(e, http.MethodPost, "/v1/revenue/adjustments", body)
	if w.Code != http.StatusOK {
		t.Fatalf("create status %d %s", w.Code, w.Body)
	}
	if hooks.idempotencyScope != CreateAdjustmentScope {
		t.Fatalf("create middleware scope=%q", hooks.idempotencyScope)
	}

	hooks = kitHooks{}
	id := uuid.New()
	w = do(e, http.MethodPost, "/v1/revenue/adjustments/"+id.String()+"/reverse", `{"reason":"撤销理由够长测试"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("reverse status %d %s", w.Code, w.Body)
	}
	if hooks.idempotencyScope != ReverseAdjustmentScope {
		t.Fatalf("reverse middleware scope=%q", hooks.idempotencyScope)
	}
}

func TestCreateAdjustmentOK(t *testing.T) {
	f := &fakeSvc{createOut: sampleAdjustment()}
	w := do(newAdminEngine(f, nil, nil), http.MethodPost, "/v1/revenue/adjustments",
		`{"amount":1234,"reason":"补录线下收款","effective_on":"2026-03-01"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	want := decimal.RequireFromString("12.34")
	if !f.lastCreate.Amount.Equal(want) || f.lastCreate.EffectiveOn != "2026-03-01" {
		t.Fatalf("入参 %+v", f.lastCreate)
	}
}

func TestCreateAdjustmentUnknownField(t *testing.T) {
	w := do(newAdminEngine(&fakeSvc{}, nil, nil), http.MethodPost, "/v1/revenue/adjustments",
		`{"amount":1234,"reason":"补录线下收款","effective_on":"2026-03-01","x":1}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
}

func TestReverseAdjustmentBadID(t *testing.T) {
	w := do(newAdminEngine(&fakeSvc{}, nil, nil), http.MethodPost, "/v1/revenue/adjustments/not-uuid/reverse",
		`{"reason":"撤销理由够长测试"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status %d", w.Code)
	}
}

func TestReverseAdjustmentOK(t *testing.T) {
	id := uuid.MustParse("22222222-2222-4222-8222-222222222222")
	f := &fakeSvc{reverseOut: sampleAdjustment()}
	w := do(newAdminEngine(f, nil, nil), http.MethodPost, "/v1/revenue/adjustments/"+id.String()+"/reverse",
		`{"reason":"撤销理由够长测试"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.lastReverseID != id || f.lastReverseReason != "撤销理由够长测试" {
		t.Fatalf("reverse 入参 id=%v reason=%q", f.lastReverseID, f.lastReverseReason)
	}
}

func TestUserTrafficRejectsIdentity(t *testing.T) {
	f := &fakeSvc{}
	w := do(newAdminEngine(f, nil, nil), http.MethodGet, "/v1/dashboard/traffic/users?identity=x", "")
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.userTrafficCalled {
		t.Fatal("不应调用 UserTraffic")
	}
}

func TestRevenueTimeseriesQuery(t *testing.T) {
	f := &fakeSvc{revenueSeries: service.RevenueSeries{Days: 30}}
	w := do(newAdminEngine(f, nil, nil), http.MethodGet, "/v1/revenue/timeseries?days=30", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if f.lastRevenueDays != 30 {
		t.Fatalf("query days %d", f.lastRevenueDays)
	}
}

func TestStatsTimeseriesBadDays(t *testing.T) {
	w := do(newAdminEngine(&fakeSvc{}, nil, nil), http.MethodGet, "/v1/stats/timeseries?days=abc", "")
	if w.Code != http.StatusBadRequest && w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
}

func TestReverseAdjustmentConflict(t *testing.T) {
	f := &fakeSvc{reverseErr: errs.Newf(errs.Conflict, "该调整已撤销")}
	id := uuid.NewString()
	w := do(newAdminEngine(f, nil, nil), http.MethodPost, "/v1/revenue/adjustments/"+id+"/reverse",
		`{"reason":"撤销理由够长测试"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d", w.Code)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if env.Error.Code != "conflict" {
		t.Fatalf("code %q", env.Error.Code)
	}
}

func sampleAdjustment() service.Adjustment {
	return service.Adjustment{
		ID: uuid.New(), Amount: decimal.New(1234, -2),
		Reason: "补录线下收款", EffectiveOn: "2026-03-01", CreatedBy: uuid.New(),
		CreatedAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC),
	}
}

func TestRoutesRegistered(t *testing.T) {
	adm := routesOf(newAdminEngine(&fakeSvc{}, nil, nil))
	want := []string{
		"DELETE /v1/dashboard/integrity/:code/ack",
		"GET /v1/dashboard/backlog/notifications",
		"GET /v1/dashboard/renewals",
		"GET /v1/dashboard/sales",
		"GET /v1/dashboard/setup",
		"GET /v1/dashboard/sources",
		"GET /v1/dashboard/tasks",
		"GET /v1/dashboard/traffic/nodes",
		"GET /v1/dashboard/traffic/sites",
		"GET /v1/dashboard/traffic/users",
		"GET /v1/overview",
		"GET /v1/revenue/adjustments",
		"GET /v1/revenue/timeseries",
		"GET /v1/stats/timeseries",
		"GET /v1/system/diagnostics",
		"GET /v1/system/status",
		"GET /v1/system/table-sizes",
		"POST /v1/dashboard/integrity/:code/ack",
		"POST /v1/revenue/adjustments",
		"POST /v1/revenue/adjustments/:id/reverse",
	}
	if strings.Join(adm, "\n") != strings.Join(want, "\n") {
		t.Fatalf("路由:\n%s", strings.Join(adm, "\n"))
	}
}

func (f *fakeSvc) SetupChecklist(context.Context) (service.SetupChecklist, error) {
	return f.setup, nil
}

func (f *fakeSvc) Diagnostics(context.Context) (service.Diagnostics, error) {
	return service.Diagnostics{Fields: []service.DiagnosticField{}}, nil
}
