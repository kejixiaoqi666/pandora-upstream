package handler

// 节点端收敛接口的 handler 测试：不连库（真路径在 app 的 fleet_rollout_cmd_pg_test.go）。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

func newOpsEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	New(service.New(nil, nil, nil)).RegisterOps(e.Group("/v1"))
	return e
}

// 收敛的四条路由只挂运维套接字：后台引擎上一条都没有。
func TestRolloutRoutesOnlyOnOps(t *testing.T) {
	for _, ri := range newUpgradeEngine(nil).Routes() {
		if strings.Contains(ri.Path, "rollout") {
			t.Errorf("后台不该有收敛的路由：%s %s", ri.Method, ri.Path)
		}
	}
	got := map[string]bool{}
	for _, ri := range newOpsEngine().Routes() {
		got[ri.Method+" "+ri.Path] = true
	}
	for _, want := range []string{
		"GET /v1/servers/rollout", "PATCH /v1/servers/rollout",
		"PUT /v1/servers/rollout/excluded/:id", "DELETE /v1/servers/rollout/excluded/:id",
	} {
		if !got[want] {
			t.Errorf("运维套接字上缺 %s", want)
		}
	}
}

// 请求在到库之前就能判的：字段格式、未知字段、这一版不收的 mode=on。
func TestRolloutRequestValidation(t *testing.T) {
	e := newOpsEngine()
	w := doReq(e, http.MethodPatch, "/v1/servers/rollout", `{"mode":"on"}`)
	expectErr(t, w, errs.ValidationFailed, "mode")
	if !strings.Contains(w.Body.String(), "这一版还不能下发") {
		t.Fatalf("拒绝 on 的话应带给调用方：%s", w.Body)
	}
	expectErr(t, doReq(e, http.MethodPatch, "/v1/servers/rollout", `{"mode":"auto"}`), errs.ValidationFailed, "mode")
	expectErr(t, doReq(e, http.MethodPatch, "/v1/servers/rollout", `{"target":"latest"}`), errs.ValidationFailed, "target")
	expectErr(t, doReq(e, http.MethodPatch, "/v1/servers/rollout", `{"pilots":["nope"]}`), errs.ValidationFailed, "pilots")
	expectErr(t, doReq(e, http.MethodPatch, "/v1/servers/rollout", `{}`), errs.ValidationFailed, "rollout")
	expectErr(t, doReq(e, http.MethodPatch, "/v1/servers/rollout", `{"force":true}`), errs.BadRequest, "")
	expectErr(t, doReq(e, http.MethodPut, "/v1/servers/rollout/excluded/nope", `{"reason":"x"}`), errs.ValidationFailed, "id")
	expectErr(t, doReq(e, http.MethodPut, "/v1/servers/rollout/excluded/"+uuid.NewString(), `{"reason":"  "}`), errs.ValidationFailed, "reason")
	expectErr(t, doReq(e, http.MethodDelete, "/v1/servers/rollout/excluded/nope", ""), errs.ValidationFailed, "id")
}

func TestRolloutResponseShape(t *testing.T) {
	// 没有目标、什么都没有：target 与 reason 是 null，三个列表是空数组不是 null
	raw, err := json.Marshal(rolloutFrom(service.RolloutView{
		Config: service.RolloutConfig{Mode: service.RolloutOff},
		Plan:   service.RolloutPlan{State: service.RolloutIdle, Reason: "off"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if top["target"] != nil || top["reason"] != "off" || top["mode"] != "off" || top["follow"] != false {
		t.Fatalf("空设置的响应不对：%s", raw)
	}
	for _, k := range []string{"pilots", "excluded", "machines"} {
		if list, ok := top[k].([]any); !ok || len(list) != 0 {
			t.Fatalf("%s 应是空数组：%s", k, raw)
		}
	}

	a, b := uuid.MustParse("22222222-2222-4222-8222-222222222222"), uuid.MustParse("11111111-1111-4111-8111-111111111111")
	since := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	until := since.Add(15 * time.Minute)
	got := rolloutFrom(service.RolloutView{
		Config: service.RolloutConfig{
			Mode: service.RolloutObserve, Follow: true, TargetManifestSHA: strings.Repeat("c", 64), TargetVersion: "v9", TargetSerial: 9,
			TargetSince: since, Pilots: []uuid.UUID{a, b}, Excluded: map[uuid.UUID]string{a: "线路在修", b: "客户要求"}, UpdatedAt: since,
		},
		Plan: service.RolloutPlan{
			State: service.RolloutRolling, Total: 3, OnTarget: 1, Soaked: 1, Open: 1, Limit: 5,
			Machines: []service.RolloutMachineView{
				{ServerID: a, InstanceID: a, ServerName: "tokyo", Decision: service.RolloutDecisionSend},
				{ServerID: b, InstanceID: b, ServerName: "osaka", Decision: service.RolloutDecisionWait, Reason: "backoff", Until: &until},
			},
		},
	})
	if got.Target == nil || got.Target.Version != "v9" || got.Target.Serial != 9 || !got.Target.Since.Equal(since) || got.Reason != nil ||
		got.Total != 3 || got.OnTarget != 1 || got.Soaked != 1 || got.Open != 1 || got.Limit != 5 {
		t.Fatalf("设置与计数不对：%+v", got)
	}
	// 试点保持给定的顺序（它就是优先顺序）；暂不升名单按服务器 id（map 的遍历顺序不稳）
	if got.Pilots[0] != a || got.Pilots[1] != b || got.Excluded[0].ServerID != b || got.Excluded[1].ServerID != a || got.Excluded[1].Reason != "线路在修" {
		t.Fatalf("名单的顺序不对：%+v %+v", got.Pilots, got.Excluded)
	}
	if m := got.Machines; len(m) != 2 || m[0].Reason != nil || m[0].Until != nil || m[1].Reason == nil || *m[1].Reason != "backoff" || !m[1].Until.Equal(until) {
		t.Fatalf("机器的处置不对：%+v", got.Machines)
	}
}
