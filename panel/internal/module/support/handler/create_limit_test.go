package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// limitedEngine 是带真实建单限流（miniredis）的用户端引擎，固定一个登录账号。
func limitedEngine(t *testing.T, svc Service) *gin.Engine {
	t.Helper()
	_, rdb := testkit.Redis(t)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	p := authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: authn.AudiencePublic}
	e.Use(func(c *gin.Context) { authn.Set(c, p); c.Next() })
	New(svc, ratelimit.New(rdb)).RegisterPublic(e.Group("/v1"), route.Kit{RequireAuth: pass, Idempotency: func(string) gin.HandlerFunc { return pass }})
	return e
}

const validCreate = `{"subject":"节点连不上","category":"other","body":"香港节点从昨晚开始一直连不上"}`

// 建单限流只数输入校验通过的请求：校验失败的（400 / 422）不占名额、不进 service；
// 校验通过的照样每小时 CreatePerHour 次，第 CreatePerHour+1 次 429 且不进 service。
func TestCreateRateLimitCountsOnlyValidInput(t *testing.T) {
	now := time.Now().UTC()
	calls := 0
	f := &fakeSvc{create: func(in service.CreateInput) (service.Ticket, error) {
		calls++
		return service.Ticket{ID: uuid.New(), TicketNo: "TK", Subject: in.Subject, Category: in.Category, Priority: "normal",
			Status: "open", CreatedAt: now, UpdatedAt: now, MessageCount: 1, LastReplyAt: now}, nil
	}}
	e := limitedEngine(t, f)

	ids := make([]string, service.RoundImageLimit+1)
	for i := range ids {
		ids[i] = `"` + uuid.NewString() + `"`
	}
	invalid := map[string]struct {
		body string
		code int
	}{
		"正文太短":   {`{"subject":"节点连不上","category":"other","body":"短"}`, http.StatusUnprocessableEntity},
		"标题太短":   {`{"subject":"短","category":"other","body":"香港节点从昨晚开始一直连不上"}`, http.StatusUnprocessableEntity},
		"没选分类":   {`{"subject":"节点连不上","body":"香港节点从昨晚开始一直连不上"}`, http.StatusUnprocessableEntity},
		"未知分类":   {`{"subject":"节点连不上","category":"bogus","body":"香港节点从昨晚开始一直连不上"}`, http.StatusUnprocessableEntity},
		"图片太多":   {`{"subject":"节点连不上","category":"other","body":"香港节点从昨晚开始一直连不上","attachment_ids":[` + strings.Join(ids, ",") + `]}`, http.StatusUnprocessableEntity},
		"订单号格式错": {`{"subject":"节点连不上","category":"other","body":"香港节点从昨晚开始一直连不上","order_id":"x"}`, http.StatusUnprocessableEntity},
		"未知字段":   {`{"subject":"节点连不上","category":"other","body":"香港节点从昨晚开始一直连不上","priority":"urgent"}`, http.StatusBadRequest},
	}
	// 每种失败各发 CreatePerHour 次，总数远超上限
	for name, c := range invalid {
		for i := 0; i < CreatePerHour; i++ {
			if w := do(e, http.MethodPost, "/v1/support/tickets", c.body); w.Code != c.code {
				t.Fatalf("%s 第 %d 次：期望 %d，得 %d %s", name, i+1, c.code, w.Code, w.Body.String())
			}
		}
	}
	if calls != 0 {
		t.Fatalf("校验失败的不该进 service：%d", calls)
	}
	for i := 0; i < CreatePerHour; i++ {
		if w := do(e, http.MethodPost, "/v1/support/tickets", validCreate); w.Code != http.StatusCreated {
			t.Fatalf("第 %d 张合法建单应 201，得 %d %s", i+1, w.Code, w.Body.String())
		}
	}
	if w := do(e, http.MethodPost, "/v1/support/tickets", validCreate); w.Code != http.StatusTooManyRequests {
		t.Fatalf("第 %d 张应 429，得 %d", CreatePerHour+1, w.Code)
	}
	if calls != CreatePerHour {
		t.Fatalf("超限的不该进 service：%d", calls)
	}
	// 超限后输入不合法的仍先回 422，告诉用户哪里填错
	mustStatus(t, do(e, http.MethodPost, "/v1/support/tickets", invalid["正文太短"].body), http.StatusUnprocessableEntity)
}

// 要查库才知道的失败（未结上限 409、订单不存在、图片失效等，在 service 里）发生在占名额之后，照样占名额：
// 这类请求会碰库，不能无限试。
func TestCreateRateLimitCountsServiceFailures(t *testing.T) {
	calls := 0
	f := &fakeSvc{create: func(service.CreateInput) (service.Ticket, error) {
		calls++
		return service.Ticket{}, errs.Newf(errs.Conflict, "您有 5 个进行中的工单")
	}}
	e := limitedEngine(t, f)
	for i := 0; i < CreatePerHour; i++ {
		if w := do(e, http.MethodPost, "/v1/support/tickets", validCreate); w.Code != http.StatusConflict {
			t.Fatalf("第 %d 次应 409，得 %d", i+1, w.Code)
		}
	}
	w := do(e, http.MethodPost, "/v1/support/tickets", validCreate)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("第 %d 次应 429，得 %d", CreatePerHour+1, w.Code)
	}
	if calls != CreatePerHour {
		t.Fatalf("超限的不该进 service：%d", calls)
	}
}
