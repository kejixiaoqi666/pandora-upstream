package handler

// 服务器与节点接口的 handler 测试：不连库，只测在碰数据库之前就返回的路径
// （路由、路径参数、请求体、字段校验）与 DTO 形状（对照前端 screens/nodes/schemas.ts）。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// newInventoryEngine 用一个没有数据库的 service 挂好后台路由。
func newInventoryEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: pass,
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	New(service.New(nil, nil, nil, nil)).RegisterAdmin(e.Group("/v1"), kit)
	return e
}

func doInventory(e *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// inventoryExpectErr 核对错误响应的状态码、错误码与字段。
func inventoryExpectErr(t *testing.T, w *httptest.ResponseRecorder, code errs.Code, field string) {
	t.Helper()
	if w.Code != errs.New(code).Status() {
		t.Fatalf("状态码 %d，期望 %d：%s", w.Code, errs.New(code).Status(), w.Body)
	}
	var env struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("错误信封解析失败: %v %s", err, w.Body)
	}
	if env.Error.Code != string(code) {
		t.Fatalf("错误码 %q，期望 %q：%s", env.Error.Code, code, w.Body)
	}
	if field != "" && env.Error.Fields[field] == "" {
		t.Fatalf("fields 缺 %s：%v", field, env.Error.Fields)
	}
}

// inventoryKeys 把 v 编成 JSON 再取对象的键（升序）与解出的对象。
func inventoryKeys(t *testing.T, v any) ([]string, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, m
}

func inventoryExpectKeys(t *testing.T, got []string, want []string) {
	t.Helper()
	w := append([]string(nil), want...)
	sort.Strings(w)
	if strings.Join(got, ",") != strings.Join(w, ",") {
		t.Fatalf("JSON 键\n%v\n期望\n%v", got, w)
	}
}

// 以下键表照抄前端 schemas.ts，前端改了这里同改。
var (
	inventoryNodeRowKeys = []string{
		"allow_standalone_sale", "relay_only",
		"id", "node_no", "row_version", "name", "serving_status", "server_id", "server_name",
		"pools", "agent_version", "hostname", "public_ipv4", "cpu_cores", "memory_mb", "disk_gb",
		"last_heartbeat_at", "stale", "delivered_to_users", "delivery_note", "identity_serial", "movable", "created_at", "node_type", "server_host",
		"server_port", "display_name", "country_code", "region_code", "city", "sort_order", "online_users", "online_ips",
		"traffic_bytes_24h", "cpu_percent", "mem_percent", "metrics_at", "granted_plans",
		"effective_state", "last_apply_failure",
		"runtime_status", "runtime_reason", "runtime_state_at", "runtime_reason_node", "cert", "reality_target", "delivery_degraded",
		"tags", "traffic", "speed_limit_kbps", "traffic_rate_schedule", "relay_count", "ech_enabled",
	}
	inventoryNodeDetailExtra = []string{
		"traffic_rate", "protocol_config", "protocol_schema_version", "config_validated_at",
	}
	inventoryAdminNodeKeys = []string{
		"allow_standalone_sale", "relay_only",
		"id", "row_version", "name", "server_id", "pool_ids", "serving_status", "node_type",
		"server_host", "server_port", "traffic_rate", "display_name", "country_code", "protocol_config",
		"protocol_schema_version", "config_validated_at", "sort_order", "created_at", "updated_at",
		"tags", "traffic", "speed_limit_kbps", "traffic_rate_schedule",
	}
	inventoryServerKeys = []string{
		"id", "name", "status", "status_reason", "row_version", "region_code", "city", "hostname", "ddns_host", "public_ipv4", "public_ipv6",
		"private_ipv4", "architecture", "os_name", "agent_version", "last_heartbeat_at", "heartbeat_online", "transport", "configured_transports", "enrolled",
		"cpu_cores", "memory_mb", "disk_gb", "capacity_nodes", "notes", "node_count",
		"active_node_count", "serving_node_count", "never_seen_node_count", "created_at", "updated_at",
		"cpu_bp", "mem_used_mb", "mem_total_mb", "disk_used_gb", "disk_total_gb", "metrics_at",
		"binary_sha256", "upgrade", "last_upgrade",
	}
)

func TestInventoryRoutesRegistered(t *testing.T) {
	e := newInventoryEngine()
	have := map[string]bool{}
	for _, r := range e.Routes() {
		have[r.Method+" "+r.Path] = true
	}
	for _, want := range []string{
		"GET /v1/nodes", "POST /v1/nodes", "PUT /v1/nodes/order",
		"POST /v1/nodes/reality-keypair", "PATCH /v1/nodes/:id", "DELETE /v1/nodes/:id",
		"POST /v1/nodes/:id/copy", "POST /v1/nodes/:id/bind", "POST /v1/nodes/:id/unbind",
		"POST /v1/nodes/:id/activate",
		"GET /v1/nodes/:id/delete-preview", "GET /v1/node-protocol-schemas",
		"GET /v1/servers", "POST /v1/servers", "GET /v1/servers/:id", "PATCH /v1/servers/:id",
		"POST /v1/servers/:id/status", "DELETE /v1/servers/:id", "GET /v1/servers/:id/delete-preview",
	} {
		if !have[want] {
			t.Fatalf("缺路由 %s（已注册 %v）", want, have)
		}
	}
	// 换服务器已改为 bind / unbind，旧的 move 接口不应再注册。
	if have["POST /v1/nodes/:id/move"] {
		t.Fatal("POST /v1/nodes/:id/move 不应再注册")
	}
}

// status:batch 用 gin 的转义冒号注册：请求打到批量接口（422 items），不会被当成 /nodes/:id。
func TestNodeStatusBatchLiteralColon(t *testing.T) {
	e := newInventoryEngine()
	w := doInventory(e, http.MethodPost, "/v1/nodes/status:batch", `{"items":[],"serving_status":"active"}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "items")

	w = doInventory(e, http.MethodPost, "/v1/nodes/status:batch",
		`{"items":[{"id":"not-a-uuid","row_version":1}],"serving_status":"active"}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "items")

	ok := `{"items":[{"id":"` + uuid.NewString() + `","row_version":1}],"serving_status":"bogus"}`
	w = doInventory(e, http.MethodPost, "/v1/nodes/status:batch", ok)
	inventoryExpectErr(t, w, errs.ValidationFailed, "serving_status")
}

func TestInventoryPathIDNotFound(t *testing.T) {
	e := newInventoryEngine()
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, "/v1/nodes/nope", `{"row_version":1}`},
		{http.MethodPost, "/v1/nodes/nope/activate", `{"row_version":1}`},
		{http.MethodPost, "/v1/nodes/nope/copy", `{}`},
		{http.MethodPost, "/v1/nodes/nope/bind", `{"row_version":1}`},
		{http.MethodPost, "/v1/nodes/nope/unbind", `{"row_version":1}`},
		{http.MethodGet, "/v1/servers/nope", ""},
		{http.MethodPost, "/v1/servers/nope/status", `{"status":"ready","row_version":1}`},
	} {
		w := doInventory(e, c.method, c.path, c.body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s %s：状态码 %d，期望 404：%s", c.method, c.path, w.Code, w.Body)
		}
	}
}

func TestInventoryUnknownFieldRejected(t *testing.T) {
	e := newInventoryEngine()
	id := uuid.NewString()
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/nodes", `{"name":"a","bogus":1}`},
		{http.MethodPost, "/v1/nodes/" + id + "/copy", `{"name":"a","bogus":1}`},
		{http.MethodPatch, "/v1/nodes/" + id, `{"row_version":1,"bogus":1}`},
		{http.MethodPost, "/v1/servers", `{"name":"a","bogus":1}`},
		{http.MethodPatch, "/v1/servers/" + id, `{"row_version":1,"bogus":1}`},
	} {
		w := doInventory(e, c.method, c.path, c.body)
		inventoryExpectErr(t, w, errs.BadRequest, "")
	}
}

// 前端会发的请求体（basic-form.ts、bind.ts、pools.ts、servers/server-form.ts、NodeOps.tsx）都能绑定，走到 service 的校验。
func TestInventoryFrontendBodiesBind(t *testing.T) {
	e := newInventoryEngine()
	id := uuid.NewString()
	// 建节点：名字为空，绑定通过后在 service 校验处回 422 name
	w := doInventory(e, http.MethodPost, "/v1/nodes", `{"name":"","server_id":"`+id+`","node_type":"shadowsocks",
		"server_host":"203.0.113.10","server_port":8388,"protocol_config":{},"traffic_rate":1,
		"pool_ids":["`+id+`"],"display_name":"x","country_code":"HK"}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "name")
	// 建节点不绑服务器：不给 server_id、给空串都能绑定，服务器可选，绑定通过后走到 service 的校验（名字为空）
	for _, body := range []string{`{"name":""}`, `{"name":"","server_id":""}`} {
		w := doInventory(e, http.MethodPost, "/v1/nodes", body)
		inventoryExpectErr(t, w, errs.ValidationFailed, "name")
	}
	// 改节点：版本号为 0，在 service 预检处回 422 row_version
	w = doInventory(e, http.MethodPatch, "/v1/nodes/"+id, `{"row_version":0,"name":"a","display_name":"",
		"pool_ids":null,"node_type":"vless","server_host":"h.example","server_port":443,
		"traffic_rate":1.5,"country_code":null,"protocol_config":{}}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "row_version")
	// 建服务器：容量为负
	w = doInventory(e, http.MethodPost, "/v1/servers", `{"name":"s","capacity_nodes":-1,"region":"r","hostname":"h",
		"public_ipv4":"203.0.113.1","public_ipv6":"2001:db8::1","private_ipv4":"10.0.0.1","architecture":"amd64",
		"os_name":"linux","notes":"n"}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "capacity_nodes")
	// 改服务器：版本号为 0
	w = doInventory(e, http.MethodPatch, "/v1/servers/"+id, `{"row_version":0,"name":"s","capacity_nodes":3,"notes":""}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "row_version")
	// 改服务器状态：版本号为 0、状态不认识
	w = doInventory(e, http.MethodPost, "/v1/servers/"+id+"/status", `{"status":"bogus","row_version":0,"reason":"r"}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "status")
	// 删服务器、删节点、上线：版本号为 0
	for _, c := range []struct{ method, path, body string }{
		{http.MethodDelete, "/v1/servers/" + id, `{"row_version":0}`},
		{http.MethodDelete, "/v1/nodes/" + id, `{"row_version":0}`},
		{http.MethodPost, "/v1/nodes/" + id + "/activate", `{"row_version":0}`},
		{http.MethodPost, "/v1/nodes/" + id + "/bind", `{"server_id":"` + id + `","server_port":8443,"row_version":0}`},
		{http.MethodPost, "/v1/nodes/" + id + "/unbind", `{"row_version":0}`},
	} {
		w := doInventory(e, c.method, c.path, c.body)
		inventoryExpectErr(t, w, errs.ValidationFailed, "row_version")
	}
	// 排序：空列表
	w = doInventory(e, http.MethodPut, "/v1/nodes/order", `{"items":[]}`)
	inventoryExpectErr(t, w, errs.ValidationFailed, "items")
}

func TestNodeRequestFieldValidation(t *testing.T) {
	e := newInventoryEngine()
	id := uuid.NewString()
	cases := []struct {
		name, method, path, body, field string
	}{
		{"建节点不绑服务器也能走到协议校验", http.MethodPost, "/v1/nodes", `{"name":"a"}`, "node_type"},
		{"建节点服务器 id 坏", http.MethodPost, "/v1/nodes", `{"name":"a","server_id":"x"}`, "server_id"},
		{"建权限组 id 坏", http.MethodPost, "/v1/nodes", `{"name":"a","server_id":"` + id + `","pool_ids":["x"]}`, "pool_ids"},
		{"改权限组 id 坏", http.MethodPatch, "/v1/nodes/" + id, `{"row_version":1,"pool_ids":["x"]}`, "pool_ids"},
		{"改节点协议给 null", http.MethodPatch, "/v1/nodes/" + id, `{"row_version":1,"protocol_config":null}`, "protocol_config"},
		{"改节点协议给数组", http.MethodPatch, "/v1/nodes/" + id, `{"row_version":1,"protocol_config":[]}`, "protocol_config"},
		{"绑定缺服务器", http.MethodPost, "/v1/nodes/" + id + "/bind", `{"row_version":1}`, "server_id"},
		{"绑定服务器 id 坏", http.MethodPost, "/v1/nodes/" + id + "/bind", `{"row_version":1,"server_id":"x"}`, "server_id"},
		{"绑定端口越界", http.MethodPost, "/v1/nodes/" + id + "/bind", `{"row_version":1,"server_id":"` + id + `","server_port":70000}`, "server_port"},
		{"排序 id 坏", http.MethodPut, "/v1/nodes/order", `{"items":[{"id":"x","row_version":1,"sort_order":10}]}`, "items"},
		{"排序版本缺", http.MethodPut, "/v1/nodes/order", `{"items":[{"id":"` + id + `","sort_order":10}]}`, "items"},
		{"列表 id 坏", http.MethodGet, "/v1/nodes?id=x", "", "id"},
		{"列表 state 坏", http.MethodGet, "/v1/nodes?state=bogus", "", "state"},
		{"列表 limit 坏", http.MethodGet, "/v1/nodes?limit=0", "", "limit"},
		{"服务器列表状态坏", http.MethodGet, "/v1/servers?status=unhealthy", "", "status"},
		{"建服务器名字空", http.MethodPost, "/v1/servers", `{"name":" "}`, "name"},
		{"建服务器 IP 族不对", http.MethodPost, "/v1/servers", `{"name":"s","public_ipv4":"2001:db8::1"}`, "public_ipv4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := doInventory(e, c.method, c.path, c.body)
			inventoryExpectErr(t, w, errs.ValidationFailed, c.field)
		})
	}
}

func TestNodeRealityKeypairAndSchemas(t *testing.T) {
	e := newInventoryEngine()
	w := doInventory(e, http.MethodPost, "/v1/nodes/reality-keypair", "")
	if w.Code != http.StatusOK {
		t.Fatalf("状态码 %d：%s", w.Code, w.Body)
	}
	var kp nodeRealityKeypairResponse
	if err := json.Unmarshal(w.Body.Bytes(), &kp); err != nil {
		t.Fatal(err)
	}
	if kp.PrivateKey == "" || kp.PublicKey == "" || kp.PrivateKey == kp.PublicKey || len(kp.ShortID) != 8 || kp.Hint == "" {
		t.Fatalf("密钥对不对：%+v", kp)
	}

	w = doInventory(e, http.MethodGet, "/v1/node-protocol-schemas", "")
	if w.Code != http.StatusOK {
		t.Fatalf("状态码 %d：%s", w.Code, w.Body)
	}
	var body struct {
		Schemas []map[string]any `json:"schemas"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Schemas) == 0 {
		t.Fatal("schemas 为空")
	}
	for _, s := range body.Schemas {
		if _, ok := s["required"].([]any); !ok {
			t.Fatalf("required 不是数组：%v", s)
		}
		if _, ok := s["allowed_properties"].([]any); !ok {
			t.Fatalf("allowed_properties 不是数组：%v", s)
		}
	}
}

func TestNodeRowResponseShape(t *testing.T) {
	keys, m := inventoryKeys(t, nodeRowFrom(service.NodeRow{ServingStatus: "active"}))
	inventoryExpectKeys(t, keys, inventoryNodeRowKeys)
	if gp, ok := m["granted_plans"].([]any); !ok || len(gp) != 0 {
		t.Fatalf("granted_plans 应为空数组：%v", m["granted_plans"])
	}
	for _, k := range []string{"identity_serial", "cpu_percent", "metrics_at", "last_apply_failure", "cert", "reality_target"} {
		if m[k] != nil {
			t.Fatalf("%s 应为 null：%v", k, m[k])
		}
	}
	if m["serving_status"] != "active" || m["online_users"] != float64(0) {
		t.Fatalf("serving_status / online_users 不对：%v", m)
	}

	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	_, m = inventoryKeys(t, nodeRowFrom(service.NodeRow{LastApplyFailure: &service.ApplyFailure{Phase: "failed", Detail: "d", At: at}}))
	f, ok := m["last_apply_failure"].(map[string]any)
	if _, has := f["generation"]; !ok || f["phase"] != "failed" || f["detail"] != "d" || has {
		t.Fatalf("last_apply_failure 不对：%v", m["last_apply_failure"])
	}
}

func TestNodeRowResponseCert(t *testing.T) {
	at := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	notAfter := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	id := "192.0.2.10"
	_, m := inventoryKeys(t, nodeRowFrom(service.NodeRow{
		ServingStatus: "active",
		Cert: &service.NodeCertState{
			Identifier: &id,
			NotAfter:   &notAfter,
			ReportedAt: at,
		},
	}))
	cert, ok := m["cert"].(map[string]any)
	if !ok {
		t.Fatalf("cert 应为对象：%v", m["cert"])
	}
	if cert["mode"] != "acme" || cert["identifier_kind"] != "ip" {
		t.Fatalf("acme/ip：%v", cert)
	}

	_, m = inventoryKeys(t, nodeRowFrom(service.NodeRow{
		ServingStatus: "active",
		Cert: &service.NodeCertState{
			NotAfter:   &notAfter,
			ReportedAt: at,
		},
	}))
	cert = m["cert"].(map[string]any)
	if cert["mode"] != "file" || cert["identifier_kind"] != nil {
		t.Fatalf("file：%v", cert)
	}
}

func TestNodeDetailResponseShape(t *testing.T) {
	row := service.NodeRow{Detail: &service.NodeDetail{
		TrafficRate: decimal.RequireFromString("1.50"), ProtocolConfig: json.RawMessage(`{"cipher":"aes-256-gcm"}`),
	}}
	keys, m := inventoryKeys(t, nodeDetailFrom(row))
	inventoryExpectKeys(t, keys, append(append([]string{}, inventoryNodeRowKeys...), inventoryNodeDetailExtra...))
	if m["traffic_rate"] != 1.5 {
		t.Fatalf("traffic_rate = %v", m["traffic_rate"])
	}
	row.Detail.Warnings = []string{"w"}
	keys, _ = inventoryKeys(t, nodeDetailFrom(row))
	inventoryExpectKeys(t, keys, append(append(append([]string{}, inventoryNodeRowKeys...), inventoryNodeDetailExtra...), "warnings"))
}

func TestAdminNodeResponseShape(t *testing.T) {
	keys, m := inventoryKeys(t, adminNodeFrom(service.AdminNode{ServingStatus: "draft", TrafficRate: decimal.NewFromInt(1)}))
	inventoryExpectKeys(t, keys, inventoryAdminNodeKeys)
	if _, ok := m["protocol_config"].(map[string]any); !ok {
		t.Fatalf("protocol_config 应为对象：%v", m["protocol_config"])
	}
	keys, _ = inventoryKeys(t, adminNodeFrom(service.AdminNode{Warnings: []string{"w"}}))
	inventoryExpectKeys(t, keys, append(append([]string{}, inventoryAdminNodeKeys...), "warnings"))
}

func TestServerResponseShape(t *testing.T) {
	keys, m := inventoryKeys(t, serverFrom(service.Server{Status: "draft"}))
	inventoryExpectKeys(t, keys, inventoryServerKeys)
	for _, k := range []string{"cpu_bp", "mem_used_mb", "mem_total_mb", "disk_used_gb", "disk_total_gb", "metrics_at"} {
		if m[k] != nil {
			t.Fatalf("%s 应为 null：%v", k, m[k])
		}
	}
	_, m = inventoryKeys(t, serversFrom(nil))
	if s, ok := m["servers"].([]any); !ok || len(s) != 0 || m["total"] != float64(0) {
		t.Fatalf("空列表应为 []：%v", m)
	}
}

func TestNodeOptStringTriState(t *testing.T) {
	var req nodePatchRequest
	if err := json.Unmarshal([]byte(`{"row_version":1}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.PoolIDs != nil || req.CountryCode.Set {
		t.Fatal("没给的字段不应 Set")
	}
	if err := json.Unmarshal([]byte(`{"pool_ids":null,"country_code":"HK"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.PoolIDs != nil {
		t.Fatalf("pool_ids 给 null 应视为没给：%+v", req.PoolIDs)
	}
	if !req.CountryCode.Set || req.CountryCode.Value == nil || *req.CountryCode.Value != "HK" {
		t.Fatalf("字符串应为 Set 且有值：%+v", req.CountryCode)
	}
}
