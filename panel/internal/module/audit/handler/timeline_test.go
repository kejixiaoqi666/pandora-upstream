package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func TestTimelineQueryAndResponse(t *testing.T) {
	uid := uuid.MustParse("018f1234-5678-7abc-8def-0123456789ab")
	fake := &fakeSvc{
		listTotal: 3,
		listRows: []service.Row{{
			ID:         uuid.MustParse("018f1234-5678-7abc-8def-0123456789ac"),
			OccurredAt: time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
			ActorKind:  "user",
			Action:     "order.created",
			Outcome:    "success",
		}},
	}
	e, tr := newTestRouter(fake)

	code, body := getJSON(t, e, "/v1/users/"+uid.String()+"/timeline?category=orders&limit=20&offset=40")
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d，body = %s", code, body)
	}
	if fake.lastTimelineUser != uid || fake.lastTimelineCategory != "orders" {
		t.Fatalf("入参 = %v / %q", fake.lastTimelineUser, fake.lastTimelineCategory)
	}
	if fake.lastTimelinePage.Limit != 20 || fake.lastTimelinePage.Offset != 40 {
		t.Fatalf("分页 = %+v", fake.lastTimelinePage)
	}
	if len(tr.steps) != 1 || tr.steps[0] != "auth" {
		t.Fatalf("路由中间件 = %v，时间线只读，只要登录", tr.steps)
	}

	var got struct {
		Events []map[string]json.RawMessage `json:"events"`
		Total  int64                        `json:"total"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 3 || len(got.Events) != 1 {
		t.Fatalf("响应 = %+v", got)
	}
	for _, k := range wantEventKeys {
		if _, ok := got.Events[0][k]; !ok {
			t.Errorf("事件缺字段 %s，与审计列表要同形", k)
		}
	}
}

func TestTimelineRejectsBadInput(t *testing.T) {
	e, _ := newTestRouter(&fakeSvc{})
	if code, _ := getJSON(t, e, "/v1/users/not-a-uuid/timeline"); code != http.StatusUnprocessableEntity {
		t.Errorf("坏 id 状态码 = %d，要 422", code)
	}

	fake := &fakeSvc{timelineErr: errs.Invalid(map[string]string{"category": "类别不认识"})}
	e, _ = newTestRouter(fake)
	code, body := getJSON(t, e, "/v1/users/018f1234-5678-7abc-8def-0123456789ab/timeline?category=nope")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("坏类别状态码 = %d，body = %s", code, body)
	}
	var env errEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Error.Fields["category"] == "" {
		t.Errorf("错误信封 = %s", body)
	}
}
