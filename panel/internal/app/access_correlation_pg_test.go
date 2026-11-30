package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	guardsvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/google/uuid"
)

// 这里只替换线路目录，订阅渲染、凭据认证、HTTP、日志读写与归档导入均用真实实现。
type correlationNodes struct{}

func (correlationNodes) DeliverableNodes(context.Context, subsvc.NodeQuery) ([]render.Node, error) {
	return []render.Node{{Name: "示例线路", Type: "vless", Host: "entry.example.test", Port: 443, Config: map[string]any{}, TrafficRate: 1}}, nil
}
func (correlationNodes) CoverHosts(context.Context) (map[string]string, error) { return nil, nil }

func TestAccessRequestCorrelationPG(t *testing.T) {
	s := newStack(t)
	s.svc.sub.UseNodeSource(correlationNodes{})
	ctx := t.Context()
	owner, _ := s.user()
	_, admin := s.admin()
	plan, price := s.plan(1000)
	var version, cred uuid.UUID
	s.scan(`SELECT current_version_id FROM plans WHERE id = ?`, []any{plan}, &version)
	sub, err := s.svc.sub.Provision(ctx, subsvc.Provision{UserID: owner, PlanID: plan, PlanVersionID: version, Price: subsvc.PriceSnapshot{PriceID: &price, Interval: "month", IntervalCount: 1}, Actor: subsvc.Actor{Kind: subsvc.ActorSystem}, Reseller: true})
	if err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	s.scan(`SELECT id, token_encrypted FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, []any{sub.ID}, &cred, &sealed)
	token, err := s.svc.sealer.Open(sealed, subsvc.CredentialAAD(sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := s.svc.sub.PathPrefix(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	// 保留相同的末八位并改首位；同一个账号、凭据、IP 和 UA 发出两次独立请求。
	other := "0" + id[1:]
	if other == id {
		other = "1" + id[1:]
	}
	const ip = "198.51.100.107"
	for _, rid := range []string{id, other} {
		req := httptest.NewRequest(http.MethodGet, "/"+prefix+"/"+string(token), nil)
		req.Header.Set(reqid.Header, strings.ToUpper(rid))
		req.Header.Set("X-Real-IP", ip)
		req.Header.Set("User-Agent", "clash-verge/2.5.8")
		w := httptest.NewRecorder()
		s.pub.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get(reqid.Header) != rid || !strings.Contains(w.Body.String(), "entry.example.test") {
			t.Fatalf("分销客户端拉取：HTTP %d，回显编号一致=%t，包含示例线路=%t", w.Code, w.Header().Get(reqid.Header) == rid, strings.Contains(w.Body.String(), "entry.example.test"))
		}
		if n := s.count(`SELECT count(*) FROM subscription_fetch_log WHERE request_id=? AND subscription_id=? AND credential_id=? AND result='ok' AND ua_family='clash' AND node_count=1 AND bytes_sent=? AND NOT ops`, rid, sub.ID, cred, w.Body.Len()); n != 1 {
			t.Fatalf("期望一条与渲染结果、订阅份及凭据一致的拉取，得 %d 条", n)
		}
	}
	upper := strings.ToUpper(id)
	archiveID := uuid.NewString()
	at := time.Now().UTC()
	var rows []guardsvc.GatewayImportRow
	want := map[string]string{}
	for i, rid := range []*string{&upper, &archiveID, nil} {
		sourceID := "legacy:request:" + strconv.FormatInt(at.UnixNano()+int64(i), 10)
		rows = append(rows, guardsvc.GatewayImportRow{Source: "legacy", SourceID: sourceID, RequestID: rid, Kind: "request", At: at, UserID: &owner, IP: ip, Summary: "网关放行", Evidence: json.RawMessage(`{"action":"allow"}`)})
		if rid == nil {
			want[sourceID] = "null"
		} else {
			want[sourceID] = strconv.Quote(strings.ToLower(*rid))
		}
	}
	added, err := s.svc.security.ImportGatewayHistory(ctx, uuid.New(), rows, true)
	if err != nil || added.Added != 3 {
		t.Fatalf("导入三条归档：新增 %d，错误 %v", added.Added, err)
	}
	if n := s.count(`SELECT count(*) FROM guard_gateway_history WHERE source_id=? AND request_id IS NULL`, rows[2].SourceID); n != 1 {
		t.Fatal("旧归档没有保留 NULL")
	}
	if n := s.count(`SELECT count(*) FROM subscription_fetch_log WHERE request_id=?`, archiveID); n != 0 {
		t.Fatal("仅网关放行不应生成拉取记录")
	}

	// 分别读归档与拉取，按完整编号对照。旧归档必须返回显式 null，而不是少一个键。
	code, body := s.api(s.adm, admin, http.MethodGet, "/v1/guard/gateway-history?user_id="+owner.String(), "")
	var history struct {
		Rows []struct {
			RequestID json.RawMessage `json:"request_id"`
			SourceID  string          `json:"source_id"`
		} `json:"rows"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &history) != nil || len(history.Rows) != len(want) {
		t.Fatalf("网关历史：HTTP %d，%d 条", code, len(history.Rows))
	}
	for _, row := range history.Rows {
		if w, ok := want[row.SourceID]; !ok || string(row.RequestID) != w {
			t.Fatalf("网关记录 %s 的请求编号不符", row.SourceID)
		}
		delete(want, row.SourceID)
	}
	code, body = s.api(s.adm, admin, http.MethodGet, "/v1/access-log?category=subscribe&ip="+ip+"&user="+owner.String(), "")
	var access struct {
		Items []struct {
			RequestID string    `json:"request_id"`
			UserID    uuid.UUID `json:"user_id"`
			IP        string    `json:"ip"`
			Outcome   string    `json:"outcome"`
			Action    string    `json:"action"`
		} `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &access) != nil || len(access.Items) != 2 {
		t.Fatalf("订阅访问明细：HTTP %d，%d 条", code, len(access.Items))
	}
	seen := map[string]int{}
	for _, item := range access.Items {
		if item.UserID != owner || item.IP != ip || item.Action != "subscription.fetch" || item.Outcome != "ok" {
			t.Fatal("访问明细中的凭据属主、来源或服务端结果不符")
		}
		seen[item.RequestID]++
	}
	if seen[id] != 1 || seen[other] != 1 {
		t.Fatal("同尾号的两次拉取被混为一次")
	}
	t.Run("管理员全号查询", func(t *testing.T) {
		checkRequestLookup(t, s, admin, id, other, archiveID, rows[0], sub.ID, cred, string(token))
	})
}
