package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

func (f *fakeSettings) Retention(ctx context.Context) (service.Retention, error) {
	return service.DefaultRetention(), nil
}

func (f *fakeSettings) SetRetention(ctx context.Context, v service.Retention) error {
	return nil
}

type fakeRetention struct {
	fakeSettings
	r service.Retention
}

func (f *fakeRetention) Retention(ctx context.Context) (service.Retention, error) { return f.r, nil }

func (f *fakeRetention) SetRetention(ctx context.Context, v service.Retention) error {
	if err := service.ValidateRetention(v); err != nil {
		return err
	}
	f.r = v
	return nil
}

func TestRetentionRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeRetention{r: service.DefaultRetention()}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	auth := map[string]string{"X-Test-Auth": "1"}

	if rec := do(e, http.MethodGet, "/v1/settings/retention", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录 status %d", rec.Code)
	}

	rec := do(e, http.MethodGet, "/v1/settings/retention", "", auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status %d", rec.Code)
	}
	var out retentionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != len(service.RetentionItems) || out.WeeklyFullBackup {
		t.Fatalf("响应 %+v", out)
	}
	// 没有表的项也给 []，不是 null
	if !strings.Contains(rec.Body.String(), `"field":"audit_session_days","days":90,"default":90,"min":30,"max":400,"tables":[]`) {
		t.Fatalf("响应形状 %s", rec.Body.String())
	}

	days := map[string]int{}
	for _, it := range service.RetentionItems {
		days[it.Field] = it.Default
	}
	days["fetch_log_days"] = 14
	body, _ := json.Marshal(map[string]any{"days": days, "weekly_full_backup": true})
	rec = do(e, http.MethodPost, "/v1/settings/retention", string(body), auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("post status %d body %s", rec.Code, rec.Body.String())
	}
	if fake.r.Get("fetch_log_days") != 14 || !fake.r.WeeklyFullBackup {
		t.Fatalf("没写进去 %+v", fake.r)
	}

	// 缺开关、多一项未知的、缺一项：422，字段落在对应的键上
	for _, tc := range []struct{ body, field string }{
		{`{"days":{}}`, "weekly_full_backup"},
		{`{"days":{"nope_days":3},"weekly_full_backup":false}`, "days.nope_days"},
		{`{"days":{"fetch_log_days":31},"weekly_full_backup":false}`, "days.traffic_reports_days"},
	} {
		rec = do(e, http.MethodPost, "/v1/settings/retention", tc.body, auth)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"`+tc.field+`"`) {
			t.Fatalf("%s: status %d body %s", tc.body, rec.Code, rec.Body.String())
		}
	}
	// 多带顶层字段：400
	if rec = do(e, http.MethodPost, "/v1/settings/retention", `{"days":{},"weekly_full_backup":true,"x":1}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 status %d", rec.Code)
	}
}
