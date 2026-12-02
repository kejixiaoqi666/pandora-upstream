package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// alertsFake 记下告警中心的调用。
type alertsFake struct {
	listOpen   []bool
	listLimit  int
	listOffset int
	acked      []uuid.UUID
	ackAllN    int
}

func (f *alertsFake) ListAlerts(_ context.Context, openOnly bool, limit, offset int) (service.AlertPage, error) {
	f.listOpen = append(f.listOpen, openOnly)
	f.listLimit, f.listOffset = limit, offset
	at := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	return service.AlertPage{
		Items: []service.AlertView{{ID: uuid.MustParse("22222222-2222-4222-8222-222222222222"), Source: "sub_defense", Severity: "warn",
			Title: "订阅疑似泄露", Detail: "d", Advice: "a", Hits: 3, FirstAt: at, LastAt: at}},
		Total: 1, Open: 1,
	}, nil
}

func (f *alertsFake) AckAlert(_ context.Context, id uuid.UUID) (service.AlertView, error) {
	if id == uuid.Nil {
		return service.AlertView{}, errs.New(errs.NotFound)
	}
	f.acked = append(f.acked, id)
	now := time.Now()
	return service.AlertView{ID: id, Source: "integrity", Severity: "critical", Hits: 1, AckedAt: &now}, nil
}

func (f *alertsFake) AckAllAlerts(context.Context) (int, error) { return f.ackAllN, nil }

func TestListAlerts(t *testing.T) {
	fake := &fakeNotify{}
	e, _ := setupEngine(fake)
	rec := doNotify(e, http.MethodGet, "/v1/alerts?limit=500&offset=20", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var body struct {
		Alerts []map[string]any `json:"alerts"`
		Total  int              `json:"total"`
		Open   int              `json:"open"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Alerts) != 1 || body.Total != 1 || body.Open != 1 {
		t.Fatalf("body %s", rec.Body)
	}
	for _, k := range []string{"id", "source", "severity", "title", "server", "detail", "advice", "hits", "first_at", "last_at", "acked_at"} {
		if _, ok := body.Alerts[0][k]; !ok {
			t.Fatalf("缺字段 %s：%s", k, rec.Body)
		}
	}
	if len(fake.listOpen) != 1 || !fake.listOpen[0] || fake.listLimit != alertListMax || fake.listOffset != 20 {
		t.Fatalf("调用 %+v %d %d", fake.listOpen, fake.listLimit, fake.listOffset)
	}

	if rec := doNotify(e, http.MethodGet, "/v1/alerts?state=all", ""); rec.Code != http.StatusOK || fake.listOpen[1] {
		t.Fatalf("state=all：%d %+v", rec.Code, fake.listOpen)
	}
	if rec := doNotify(e, http.MethodGet, "/v1/alerts?state=x", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("state=x：%d", rec.Code)
	}
}

func TestAckAlert(t *testing.T) {
	fake := &fakeNotify{}
	fake.ackAllN = 4
	e, _ := setupEngine(fake)
	id := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	rec := doNotify(e, http.MethodPost, "/v1/alerts/"+id.String()+"/ack", "")
	if rec.Code != http.StatusOK || len(fake.acked) != 1 || fake.acked[0] != id {
		t.Fatalf("ack：%d %s", rec.Code, rec.Body)
	}
	if rec := doNotify(e, http.MethodPost, "/v1/alerts/not-a-uuid/ack", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("坏 id：%d", rec.Code)
	}
	rec = doNotify(e, http.MethodPost, "/v1/alerts/ack-all", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"acked":4}` {
		t.Fatalf("ack-all：%d %s", rec.Code, rec.Body)
	}
}
