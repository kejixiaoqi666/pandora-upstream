package service

// 节点建改、排序与纪元通知的 PG 集成测试。

import (
	"encoding/json"
	"github.com/google/uuid"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestNodeCreateDefaultsAndRedact(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "nd-cr")
	tcp := e.ssNode(t, ctx, srv.ID, "ss-tcp", 22001)
	var l4 string
	if err := e.row(ctx, `SELECT listen_l4 FROM nodes WHERE id = ?`, tcp.ID).Scan(&l4); err != nil {
		t.Fatal(err)
	}
	if l4 != "tcp+udp" {
		t.Fatalf("shadowsocks listen_l4=%q", l4)
	}
	if !tcp.TrafficRate.Equal(decimal.NewFromInt(1)) {
		t.Fatalf("缺省倍率 1.00：%s", tcp.TrafficRate)
	}
	hy2, err := e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("hy2-sec"), ServerID: &srv.ID, NodeType: "hysteria2",
		ServerHost: "203.0.113.10", ServerPort: 22002, ProtocolConfig: json.RawMessage(invHy2SecretField),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT listen_l4 FROM nodes WHERE id = ?`, hy2.ID).Scan(&l4); err != nil {
		t.Fatal(err)
	}
	if l4 != "udp" {
		t.Fatalf("hysteria2 listen_l4=%q", l4)
	}
	if strings.Contains(string(hy2.ProtocolConfig), invHy2Secret) {
		t.Fatalf("回包不应含明文密钥：%s", hy2.ProtocolConfig)
	}
	n443, err := e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("ss-443"), ServerID: &srv.ID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.10", ServerPort: 443, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(n443.Warnings) == 0 {
		t.Fatal("443 在普通地址上应有一条警告")
	}
}

func TestNodeCreateConflicts(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "nd-conf")
	first := e.ssNode(t, ctx, srv.ID, "dup", 22010)
	err := e.invSavepoint(t, ctx, func() error {
		_, err := e.svc.CreateNode(ctx, NodeInput{
			Name: first.Name, ServerID: &srv.ID, NodeType: "shadowsocks",
			ServerHost: "203.0.113.10", ServerPort: 22011, ProtocolConfig: json.RawMessage(invSSConfig),
		})
		return err
	})
	ee := invWantCode(t, err, errs.Conflict)
	if ee.Fields["name"] == "" {
		t.Fatalf("重名应标 name：%v", ee.Fields)
	}
	pool := e.pool(t, ctx, "disabled")
	_, err = e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("bad-pool"), ServerID: &srv.ID, PoolIDs: []uuid.UUID{pool}, NodeType: "shadowsocks",
		ServerHost: "203.0.113.10", ServerPort: 22012, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	_ = invWantCode(t, err, errs.ValidationFailed)
	small := e.server(t, ctx, "nd-cap")
	one := 1
	_, err = e.svc.PatchServer(ctx, small.ID, ServerPatch{RowVersion: small.RowVersion, CapacityNodes: &one})
	if err != nil {
		t.Fatal(err)
	}
	_ = e.ssNode(t, ctx, small.ID, "full-1", 22013)
	_, err = e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("full-2"), ServerID: &small.ID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.10", ServerPort: 22014, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	_ = invWantCode(t, err, errs.Conflict)
	ret := e.server(t, ctx, "nd-ret")
	if err := e.exec(ctx, `UPDATE servers SET status = 'retired', retired_at = now() WHERE id = ?`, ret.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("on-ret"), ServerID: &ret.ID, NodeType: "shadowsocks",
		ServerHost: "203.0.113.10", ServerPort: 22015, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	_ = invWantCode(t, err, errs.Conflict)
}

func TestNodePatchSecretsAndPool(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "nd-patch")
	e.enroll(t, ctx, srv.ID)
	hy2, err := e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("hy2-p"), ServerID: &srv.ID, NodeType: "hysteria2",
		ServerHost: "203.0.113.10", ServerPort: 22020, ProtocolConfig: json.RawMessage(invHy2SecretField),
	})
	if err != nil {
		t.Fatal(err)
	}
	stale := hy2.RowVersion + 1
	_, err = e.svc.PatchNode(ctx, hy2.ID, NodePatch{RowVersion: stale, ProtocolConfig: json.RawMessage(`{"bandwidth":{"up":100}}`)})
	_ = invWantCode(t, err, errs.Conflict)
	patchCfg := json.RawMessage(`{"cert_path":"/etc/pandora-native/certs/t.pem","key_path":"/etc/pandora-native/certs/t.key","bandwidth":{"up":100},"obfs":{"type":"salamander"}}`)
	got, err := e.svc.PatchNode(ctx, hy2.ID, NodePatch{RowVersion: hy2.RowVersion, ProtocolConfig: patchCfg})
	if err != nil {
		t.Fatal(err)
	}
	var pw string
	if err := e.row(ctx, `SELECT protocol_config->'obfs'->>'password' FROM nodes WHERE id = ?`, hy2.ID).Scan(&pw); err != nil {
		t.Fatal(err)
	}
	if pw != invHy2Secret {
		t.Fatalf("库里密码应保留：%q", pw)
	}
	ssType := "shadowsocks"
	_, err = e.svc.PatchNode(ctx, got.ID, NodePatch{
		RowVersion: got.RowVersion, NodeType: &ssType, ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT protocol_config->'obfs'->>'password' FROM nodes WHERE id = ?`, hy2.ID).Scan(&pw); err == nil && pw == invHy2Secret {
		t.Fatal("换 shadowsocks 后不应仍留 hy2 的 obfs 密码")
	}
	pool := e.pool(t, ctx, "active")
	active := e.ssNode(t, ctx, srv.ID, "act-pool", 22021)
	if _, err := e.svc.ActivateNode(ctx, active.ID, active.RowVersion); err != nil {
		t.Fatal(err)
	}
	active, _ = e.svc.GetAdminNode(ctx, active.ID)
	_, err = e.svc.PatchNode(ctx, active.ID, NodePatch{RowVersion: active.RowVersion, PoolIDs: &[]uuid.UUID{}})
	_ = invWantCode(t, err, errs.ValidationFailed)
	retired, err := e.svc.retireNodeForTest(ctx, active.ID, active.RowVersion, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.PatchNode(ctx, retired.ID, NodePatch{RowVersion: retired.RowVersion, PoolIDs: &[]uuid.UUID{pool}})
	_ = invWantCode(t, err, errs.Conflict)
}

func TestNodePatchEpochOnlyWhenNeededCommitted(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	srv := e.server(t, ctx, "nd-ep")
	n := e.ssNode(t, ctx, srv.ID, "ep", 22030)
	full, err := e.svc.GetAdminNode(ctx, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	c0 := e.epoch(t, ConfigEpochKey)
	u0 := e.epoch(t, UsersEpochKey)
	got, err := e.svc.PatchNode(ctx, n.ID, NodePatch{
		RowVersion: full.RowVersion, ProtocolConfig: full.ProtocolConfig,
		ServerPort: full.ServerPort,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.RowVersion != full.RowVersion+1 {
		t.Fatalf("row_version 应 +1：%d→%d", full.RowVersion, got.RowVersion)
	}
	if e.epoch(t, ConfigEpochKey) != c0 {
		t.Fatal("原样带回协议与端口时不应推进 ConfigEpoch")
	}
	port := *full.ServerPort + 1
	_, err = e.svc.PatchNode(ctx, got.ID, NodePatch{RowVersion: got.RowVersion, ServerPort: &port})
	if err != nil {
		t.Fatal(err)
	}
	if e.epoch(t, ConfigEpochKey) != c0+1 {
		t.Fatalf("改端口应 ConfigEpoch +1")
	}
	pool := e.pool(t, ctx, "active")
	full, _ = e.svc.GetAdminNode(ctx, n.ID)
	c1 := e.epoch(t, ConfigEpochKey)
	_, err = e.svc.PatchNode(ctx, n.ID, NodePatch{
		RowVersion: full.RowVersion, PoolIDs: &[]uuid.UUID{pool},
	})
	if err != nil {
		t.Fatal(err)
	}
	if e.epoch(t, UsersEpochKey) != u0+1 {
		t.Fatal("换池应 UsersEpoch +1")
	}
	if e.epoch(t, ConfigEpochKey) != c1 {
		t.Fatal("换池不应动 ConfigEpoch")
	}
}

func TestNodeReorder(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "nd-reorder")
	a := e.ssNode(t, ctx, srv.ID, "ord-1", 22050)
	b := e.ssNode(t, ctx, srv.ID, "ord-2", 22051)
	if err := e.svc.ReorderNodes(ctx, []NodeOrderItem{
		{ID: a.ID, RowVersion: a.RowVersion, SortOrder: 5},
		{ID: b.ID, RowVersion: b.RowVersion, SortOrder: 15},
	}); err != nil {
		t.Fatal(err)
	}
	var sa, sb int
	_ = e.row(ctx, `SELECT sort_order FROM nodes WHERE id = ?`, a.ID).Scan(&sa)
	_ = e.row(ctx, `SELECT sort_order FROM nodes WHERE id = ?`, b.ID).Scan(&sb)
	if sa != 5 || sb != 15 {
		t.Fatalf("排序应为 5/15，得 %d/%d", sa, sb)
	}
	a, _ = e.svc.GetAdminNode(ctx, a.ID)
	b, _ = e.svc.GetAdminNode(ctx, b.ID)
	err := e.svc.ReorderNodes(ctx, []NodeOrderItem{
		{ID: a.ID, RowVersion: a.RowVersion - 1, SortOrder: 99},
		{ID: b.ID, RowVersion: b.RowVersion, SortOrder: 88},
	})
	_ = invWantCode(t, err, errs.Conflict)
	_ = e.row(ctx, `SELECT sort_order FROM nodes WHERE id = ?`, a.ID).Scan(&sa)
	_ = e.row(ctx, `SELECT sort_order FROM nodes WHERE id = ?`, b.ID).Scan(&sb)
	if sa != 5 || sb != 15 {
		t.Fatalf("版本冲突后排序不应变：%d/%d", sa, sb)
	}
}

// 不加密的 VLESS 裸 tcp（不带 TLS 也不带 REALITY）放行（用户 2026-11-30 定，朋友版原来回 422）：新建、改地址与端口、
// 改协议配置都能存，每次响应都带「明文、只适合可信线路」的提示；换成别的传输后提示消失。
func TestPlaintextVLESSTCPSavesWithWarning(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "vless-plain")
	warned := func(step string, n AdminNode) {
		t.Helper()
		for _, w := range n.Warnings {
			if strings.Contains(w, "明文") && strings.Contains(w, "可信线路") {
				return
			}
		}
		t.Fatalf("%s：应带明文提示，得到 %v", step, n.Warnings)
	}
	n := e.node(t, ctx, srv.ID, "vless-plain", "vless", 21101, `{"tls":0,"network":"tcp"}`)
	warned("新建", n)

	host, port := "198.51.100.20", 21102
	n, err := e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ServerHost: &host, ServerPort: &port})
	if err != nil {
		t.Fatal(err)
	}
	if n.ServerHost == nil || *n.ServerHost != host || n.ServerPort == nil || *n.ServerPort != port {
		t.Fatalf("地址端口没存上：%v %v", n.ServerHost, n.ServerPort)
	}
	warned("改地址端口", n)

	n, err = e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ProtocolConfig: json.RawMessage(`{"network":"tcp"}`)})
	if err != nil {
		t.Fatal(err)
	}
	warned("改协议配置", n)

	n, err = e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ProtocolConfig: json.RawMessage(`{"tls":0,"network":"ws","network_settings":{"path":"/vw"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Warnings) != 0 {
		t.Fatalf("ws 不加密（可套 CDN）不该有明文提示：%v", n.Warnings)
	}
}
