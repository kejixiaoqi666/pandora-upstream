package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

func (f *fakeSettings) SubscriptionRuleGroups(context.Context) ([]service.SubscriptionRuleGroup, error) {
	return service.DefaultSubscriptionRuleGroups(), nil
}

func (f *fakeSettings) SetSubscriptionRuleGroups(context.Context, []service.SubscriptionRuleGroup) error {
	return nil
}

type fakeRuleGroups struct {
	fakeSettings
	groups []service.SubscriptionRuleGroup
	got    []service.SubscriptionRuleGroup
	calls  int
	setErr error
}

func (f *fakeRuleGroups) SubscriptionRuleGroups(context.Context) ([]service.SubscriptionRuleGroup, error) {
	return f.groups, nil
}

func (f *fakeRuleGroups) SetSubscriptionRuleGroups(_ context.Context, gs []service.SubscriptionRuleGroup) error {
	f.calls++
	f.got = gs
	if f.setErr != nil {
		return f.setErr
	}
	f.groups = gs
	return nil
}

func ruleGroupsEngine(f *fakeRuleGroups) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := New(f)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	return e
}

func TestRuleGroupsGet(t *testing.T) {
	// 库里的值没有规则、没有排除国家：响应里是 [] 不是 null
	f := &fakeRuleGroups{groups: []service.SubscriptionRuleGroup{{Preset: "claude", Name: "Claude", Enabled: true}}}
	e := ruleGroupsEngine(f)
	rec := do(e, http.MethodGet, "/v1/settings/subscription/rule-groups", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401：%d", rec.Code)
	}
	rec = do(e, http.MethodGet, "/v1/settings/subscription/rule-groups", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	want := `{"rule_groups":[{"preset":"claude","name":"Claude","enabled":true,"rules":[],"exclude_countries":[]}]}`
	if got := rec.Body.String(); got != want {
		t.Fatalf("响应 %s，要 %s", got, want)
	}
}

func TestRuleGroupsSet(t *testing.T) {
	f := &fakeRuleGroups{}
	e := ruleGroupsEngine(f)
	hdrs := map[string]string{"X-Test-Auth": "1"}

	rec := do(e, http.MethodPost, "/v1/settings/subscription/rule-groups", `{"rule_groups":[]}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401：%d", rec.Code)
	}
	// 未知字段 400
	rec = do(e, http.MethodPost, "/v1/settings/subscription/rule-groups", `{"rule_groups":[],"x":1}`, hdrs)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "bad_request" {
		t.Fatalf("未知字段应 400：%d %s", rec.Code, rec.Body.String())
	}
	// 缺 rule_groups 422，不调 service
	rec = do(e, http.MethodPost, "/v1/settings/subscription/rule-groups", `{}`, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || f.calls != 0 {
		t.Fatalf("缺列表应 422 且不保存：%d calls=%d", rec.Code, f.calls)
	}

	body := `{"rule_groups":[{"preset":"","name":"视频","enabled":true,"rules":["DOMAIN,a.example"],"exclude_countries":["HK"]}]}`
	rec = do(e, http.MethodPost, "/v1/settings/subscription/rule-groups", body, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(f.got) != 1 || f.got[0].Name != "视频" || !f.got[0].Enabled || f.got[0].Rules[0] != "DOMAIN,a.example" || f.got[0].ExcludeCountries[0] != "HK" {
		t.Fatalf("交给 service 的：%+v", f.got)
	}
	var resp ruleGroupsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.RuleGroups) != 1 || resp.RuleGroups[0].Name != "视频" {
		t.Fatalf("回读最新值：%+v %v", resp, err)
	}

	// service 的校验错误原样回 422 与 fields
	f.setErr = errs.Invalid(map[string]string{"rule_groups.0.name": "组名必填"})
	rec = do(e, http.MethodPost, "/v1/settings/subscription/rule-groups", body, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("校验失败应 422：%d %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error.Fields["rule_groups.0.name"] != "组名必填" {
		t.Fatalf("fields：%s", rec.Body.String())
	}
}
