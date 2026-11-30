package handler

// 站点级 DoH 密钥后台接口的 handler 层测试：路由只挂登录、JSON 形状（前端 zod 的依据）、错误映射、id 解析。
// 业务规则（校验、唯一、吊销、答案范围）在 service/doh_keys_pg_test.go。

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeDoHKeySvc 是密钥管理接口的替身；其余方法走嵌入的 nil 接口，被调到会 panic。
type fakeDoHKeySvc struct {
	Service
	keys      []service.DoHKey
	created   service.DoHKeyCreated
	createErr error

	gotLabel, gotNote string
	gotLimit          int
	gotID             uuid.UUID
	gotReason         string
	revokeCalls       int
	updateCalls       int
}

func (f *fakeDoHKeySvc) AdminDoHKeys(context.Context) ([]service.DoHKey, error) { return f.keys, nil }

func (f *fakeDoHKeySvc) AdminCreateDoHKey(_ context.Context, label, note string, limit int) (service.DoHKeyCreated, error) {
	f.gotLabel, f.gotNote, f.gotLimit = label, note, limit
	return f.created, f.createErr
}

func (f *fakeDoHKeySvc) AdminUpdateDoHKey(_ context.Context, id uuid.UUID, note string, limit int) (service.DoHKey, error) {
	f.updateCalls++
	f.gotID, f.gotNote, f.gotLimit = id, note, limit
	return service.DoHKey{ID: id, Label: "示例云", Hint: "Qk3x", LimitPerHour: limit, Active: true, Note: note, CreatedAt: time.Unix(0, 0)}, nil
}

func (f *fakeDoHKeySvc) AdminRevokeDoHKey(_ context.Context, id uuid.UUID, reason string) error {
	f.revokeCalls++
	f.gotID, f.gotReason = id, reason
	return nil
}

func TestAdminDoHKeysUnauthenticated(t *testing.T) {
	e := domainEngine(&fakeDoHKeySvc{}, nil)
	id := uuid.New().String()
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/doh-keys", ""},
		{http.MethodPost, "/v1/doh-keys", `{"label":"x"}`},
		{http.MethodPatch, "/v1/doh-keys/" + id, `{"note":"","limit_per_hour":1}`},
		{http.MethodPost, "/v1/doh-keys/" + id + "/revoke", ""},
	} {
		if w := do(e, r.method, r.path, r.body); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未登录应 401: %d body=%s", r.method, r.path, w.Code, w.Body.String())
		}
	}
}

func TestAdminDoHKeysListShape(t *testing.T) {
	// 空列表：items 必须是 []，不能是 null（前端 zod 的 z.array 不收 null）
	e := domainEngine(&fakeDoHKeySvc{}, passAuth)
	got := decMap(t, do(e, http.MethodGet, "/v1/doh-keys", ""))
	if items, ok := got["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("items 应为 []: %v", got["items"])
	}
	limit := got["limit"].(map[string]any)
	if limit["default"] != float64(service.DefaultDoHKeyLimitPerHour) || limit["max"] != float64(service.DoHKeyLimitMax) {
		t.Fatalf("limit: %v", limit)
	}

	id, used := uuid.New(), time.Date(2026, 11, 11, 9, 40, 0, 0, time.FixedZone("x", 8*3600))
	revoked := used.Add(time.Hour)
	f := &fakeDoHKeySvc{keys: []service.DoHKey{
		{ID: id, Label: "示例云", Hint: "Qk3x", LimitPerHour: 20000, Active: true, Note: "自用", CreatedAt: used, LastUsedAt: &used},
		{ID: uuid.New(), Label: "旧", Hint: "Zp9a", LimitPerHour: 500, Active: false, CreatedAt: used, RevokedAt: &revoked},
	}}
	got = decMap(t, do(domainEngine(f, passAuth), http.MethodGet, "/v1/doh-keys", ""))
	rows := got["items"].([]any)
	first, second := rows[0].(map[string]any), rows[1].(map[string]any)
	if first["id"] != id.String() || first["label"] != "示例云" || first["hint"] != "Qk3x" || first["limit_per_hour"] != float64(20000) ||
		first["active"] != true || first["note"] != "自用" {
		t.Fatalf("first: %v", first)
	}
	// 指针字段恒在、没有值是 null；时间一律 UTC
	if v, ok := first["revoked_at"]; !ok || v != nil {
		t.Fatalf("revoked_at 应为 null: %v ok=%v", v, ok)
	}
	if first["last_used_at"] != "2026-11-11T01:40:00Z" {
		t.Fatalf("last_used_at 应是 UTC: %v", first["last_used_at"])
	}
	if v, ok := second["last_used_at"]; !ok || v != nil {
		t.Fatalf("last_used_at 应为 null: %v ok=%v", v, ok)
	}
	if second["active"] != false || second["revoked_at"] != "2026-11-11T02:40:00Z" {
		t.Fatalf("second: %v", second)
	}
}

func TestAdminCreateDoHKey(t *testing.T) {
	id := uuid.New()
	f := &fakeDoHKeySvc{created: service.DoHKeyCreated{
		Key:   service.DoHKey{ID: id, Label: "合作站", Hint: "abcd", LimitPerHour: 20000, Active: true, CreatedAt: time.Unix(0, 0)},
		Token: "pdk-abcd", URL: "https://doh.example.com/0123456789ab/pdk-abcd/dns-query",
	}}
	w := do(domainEngine(f, passAuth), http.MethodPost, "/v1/doh-keys", `{"label":"合作站","note":"借出去","limit_per_hour":0}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if f.gotLabel != "合作站" || f.gotNote != "借出去" || f.gotLimit != 0 {
		t.Fatalf("service 入参: %q %q %d", f.gotLabel, f.gotNote, f.gotLimit)
	}
	got := decMap(t, w)
	if got["token"] != "pdk-abcd" || got["url"] != f.created.URL {
		t.Fatalf("token/url: %v", got)
	}
	// 没有备用地址：backups 是 []，不是 null
	if b, ok := got["backups"].([]any); !ok || len(b) != 0 {
		t.Fatalf("backups 应为 []: %v", got["backups"])
	}
	if got["key"].(map[string]any)["id"] != id.String() {
		t.Fatalf("key: %v", got["key"])
	}
}

func TestAdminCreateDoHKeyErrors(t *testing.T) {
	// 重名等业务错误原样映射（409）
	f := &fakeDoHKeySvc{createErr: errs.Newf(errs.Conflict, "已有同名密钥")}
	w := do(domainEngine(f, passAuth), http.MethodPost, "/v1/doh-keys", `{"label":"示例云"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("重名应 409: %d body=%s", w.Code, w.Body.String())
	}
	// 多余字段在 handler 就被拒（DisallowUnknownFields），不进 service
	f = &fakeDoHKeySvc{}
	w = do(domainEngine(f, passAuth), http.MethodPost, "/v1/doh-keys", `{"label":"x","token":"pdk-自己指定"}`)
	if w.Code < 400 || w.Code >= 500 || f.gotLabel != "" {
		t.Fatalf("多余字段应 4xx 且不调 service: %d label=%q", w.Code, f.gotLabel)
	}
}

func TestAdminUpdateDoHKey(t *testing.T) {
	f := &fakeDoHKeySvc{}
	e := domainEngine(f, passAuth)
	id := uuid.New()
	w := do(e, http.MethodPatch, "/v1/doh-keys/"+id.String(), `{"note":"新备注","limit_per_hour":500}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	if f.gotID != id || f.gotNote != "新备注" || f.gotLimit != 500 {
		t.Fatalf("service 入参: %v %q %d", f.gotID, f.gotNote, f.gotLimit)
	}
	if got := decMap(t, w); got["limit_per_hour"] != float64(500) || got["note"] != "新备注" {
		t.Fatalf("响应: %v", got)
	}
	// id 不是 uuid：404「密钥不存在」，不进 service
	f.updateCalls = 0
	w = do(e, http.MethodPatch, "/v1/doh-keys/not-a-uuid", `{"note":"","limit_per_hour":1}`)
	if w.Code != http.StatusNotFound || f.updateCalls != 0 {
		t.Fatalf("坏 id 应 404 且不调 service: %d calls=%d", w.Code, f.updateCalls)
	}
}

func TestAdminRevokeDoHKey(t *testing.T) {
	f := &fakeDoHKeySvc{}
	e := domainEngine(f, passAuth)
	id := uuid.New()
	// 没有请求体：原因按空处理
	w := do(e, http.MethodPost, "/v1/doh-keys/"+id.String()+"/revoke", "")
	if w.Code != http.StatusNoContent || f.revokeCalls != 1 || f.gotID != id || f.gotReason != "" {
		t.Fatalf("无请求体: %d calls=%d id=%v reason=%q", w.Code, f.revokeCalls, f.gotID, f.gotReason)
	}
	w = do(e, http.MethodPost, "/v1/doh-keys/"+id.String()+"/revoke", `{"reason":"借出的机场不再合作"}`)
	if w.Code != http.StatusNoContent || f.gotReason != "借出的机场不再合作" {
		t.Fatalf("带原因: %d reason=%q", w.Code, f.gotReason)
	}
	f.revokeCalls = 0
	if w = do(e, http.MethodPost, "/v1/doh-keys/zzz/revoke", ""); w.Code != http.StatusNotFound || f.revokeCalls != 0 {
		t.Fatalf("坏 id 应 404 且不调 service: %d calls=%d", w.Code, f.revokeCalls)
	}
}
