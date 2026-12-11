package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/clientlog/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
)

type fakeRecorder struct{ got []service.Report }

func (f *fakeRecorder) Record(_ context.Context, r service.Report) { f.got = append(f.got, r) }

func TestClientErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := &fakeRecorder{}
	h := New(rec, nil)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterPublic(e.Group("/v1"), route.Kit{})
	h.RegisterAdmin(e.Group("/admin-x/v1"), route.Kit{})

	post := func(path, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w.Code
	}

	if c := post("/v1/client-errors", `{"source":"error","name":"TypeError","message":"boom","stack":"s","page":"#/orders"}`); c != http.StatusNoContent {
		t.Fatalf("用户端上报应回 204，实际 %d", c)
	}
	// app 由挂在哪个引擎上定，浏览器填不了；boot 是启动哨兵（core/boot-guard.js）报的整页没起来，带能力探测
	if c := post("/admin-x/v1/client-errors", `{"source":"boot","name":"SyntaxError","message":"boom","probe":"1110000"}`); c != http.StatusNoContent {
		t.Fatalf("后台上报应回 204，实际 %d", c)
	}
	// 用户碰壁：name 是提示代号
	if c := post("/v1/client-errors", `{"source":"notice","name":"checkout.sub_gone.renew","page":"#/checkout?renew=1"}`); c != http.StatusNoContent {
		t.Fatalf("碰壁上报应回 204，实际 %d", c)
	}
	if len(rec.got) != 3 || rec.got[2].Name != "checkout.sub_gone.renew" {
		t.Fatalf("碰壁上报没记下：%+v", rec.got)
	}
	rec.got = rec.got[:2]
	if len(rec.got) != 2 || rec.got[0].App != "customer" || rec.got[0].Page != "#/orders" || rec.got[1].App != "admin" || rec.got[1].Source != "boot" || rec.got[1].Probe != "1110000" {
		t.Fatalf("记下的上报不对：%+v", rec.got)
	}

	for name, c := range map[string]struct {
		body string
		want int
	}{
		"来源不在表里":   {`{"source":"x","message":"m"}`, http.StatusUnprocessableEntity},
		"多余字段":     {`{"source":"error","app":"admin"}`, http.StatusBadRequest},
		"消息过长":     {`{"source":"error","message":"` + strings.Repeat("a", 2001) + `"}`, http.StatusUnprocessableEntity},
		"碰壁代号带空格":  {`{"source":"notice","name":"checkout.sub gone"}`, http.StatusUnprocessableEntity},
		"碰壁代号没有点":  {`{"source":"notice","name":"subgone"}`, http.StatusUnprocessableEntity},
		"碰壁代号是一句话": {`{"source":"notice","name":"这一份现在不能这样操作"}`, http.StatusUnprocessableEntity},
		"请求体超 16K": {`{"source":"error","stack":"` + strings.Repeat("a", 17<<10) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		if got := post("/v1/client-errors", c.body); got != c.want {
			t.Errorf("%s：想要 %d，实际 %d", name, c.want, got)
		}
	}
	if len(rec.got) != 2 {
		t.Fatalf("被拒的上报不应记录：%+v", rec.got[2:])
	}
}
