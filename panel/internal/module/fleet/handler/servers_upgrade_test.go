package handler

// 批量在线升级的 handler 测试：不连库（服务器 DTO 的升级字段在 node 的 servers_upgrade_dto_test.go）。

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

func newUpgradeEngine(scopes *[]string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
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
	New(service.New(nil, nil, nil)).RegisterAdmin(e.Group("/v1"), kit)
	return e
}

func TestUpgradeServersValidation(t *testing.T) {
	e := newUpgradeEngine(nil)

	w := doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["nope"]}`)
	expectErr(t, w, errs.ValidationFailed, "server_ids")

	for _, body := range []string{`{"server_ids":[]}`, `{}`} {
		w = doReq(e, http.MethodPost, "/v1/servers/upgrade", body)
		expectErr(t, w, errs.ValidationFailed, "server_ids")
	}

	ids := make([]string, 51)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	w = doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":`+mustJSON(t, ids)+`}`)
	expectErr(t, w, errs.ValidationFailed, "server_ids")

	one := uuid.NewString()
	w = doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["`+one+`"],"force":true}`)
	expectErr(t, w, errs.BadRequest, "")

	// 显式空的机器名单不能当成「升整台服务器」
	w = doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["`+one+`"],"instance_ids":[]}`)
	expectErr(t, w, errs.ValidationFailed, "instance_ids")
	w = doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["`+one+`"],"instance_ids":["nope"]}`)
	expectErr(t, w, errs.ValidationFailed, "instance_ids")

	w = doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["`+uuid.NewString()+`"]}`)
	expectErr(t, w, errs.Unavailable, "")
}

func TestUpgradeServersRouteGuards(t *testing.T) {
	var scopes []string
	e := newUpgradeEngine(&scopes)
	w := doReq(e, http.MethodPost, "/v1/servers/upgrade", `{"server_ids":["`+uuid.NewString()+`"]}`)
	expectErr(t, w, errs.Unavailable, "")
	if !containsString(scopes, "server_upgrade") {
		t.Fatalf("幂等 scope 应含 server_upgrade，得到 %v", scopes)
	}
}

func TestServerUpgradeResponseShape(t *testing.T) {
	empty := serverUpgradeFrom(service.UpgradeBatch{TargetVersion: "v2026.10.21", Results: nil})
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	res, ok := top["results"].([]any)
	if !ok {
		t.Fatalf("results 应为数组，得到 %#v", top["results"])
	}
	if len(res) != 0 {
		t.Fatalf("results 应为空数组，长度 %d", len(res))
	}

	okID := uuid.New()
	missID := uuid.New()
	batch := serverUpgradeFrom(service.UpgradeBatch{
		TargetVersion: "v2026.10.21",
		Results: []service.UpgradeResult{
			{ServerID: okID, OK: true, Reason: ""},
			{ServerID: missID, OK: false, Reason: service.UpgradeBlockNotFound},
		},
	})
	raw, err = json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	items, ok := top["results"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("results 应有 2 条，得到 %#v", top["results"])
	}
	first := items[0].(map[string]any)
	if first["ok"] != true || first["reason"] != nil {
		t.Fatalf("成功条 reason 应为 null：%#v", first)
	}
	second := items[1].(map[string]any)
	if second["ok"] != false || second["reason"] != service.UpgradeBlockNotFound {
		t.Fatalf("失败条 reason 应为 not_found：%#v", second)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func containsString(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
