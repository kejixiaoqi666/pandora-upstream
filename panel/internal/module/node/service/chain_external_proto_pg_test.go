package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 多协议外部落地的能力门：入口服务器只报 chain_external_v1、没报 outbound_proto_v1 时加 vless 成员拒绝（ss 能加）；
// 两个都报才能加、文档里出站就是填的 vless；之后入口换回只报 chain_external_v1 的节点端，下发跳过 vless 成员
// （ss 成员照常），后台组上给出原因。
func TestChainExternalProtoGatePG(t *testing.T) {
	e, ctx := newInvEnv(t)
	srvE := e.readyServer(t, ctx, "入口机")
	e.enroll(t, ctx, srvE.ID)
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 21100)
	if _, err := e.svc.ActivateNode(ctx, entry.ID, entry.RowVersion); err != nil {
		t.Fatal(err)
	}
	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	vless := &ChainExternal{Type: "vless", Settings: json.RawMessage(`{"server":"v.example","server_port":443,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","tls":true,"sni":"v.example"}`)}
	ss := &ChainExternal{Type: "ss", Settings: json.RawMessage(`{"server":"s.example","server_port":8388,"method":"aes-128-gcm","password":"pw"}`)}
	nameV, nameS := "外部 vless", "外部 ss"

	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, srvE.ID, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	open := func(features ...string) *Session {
		t.Helper()
		sess, err := m.OpenInstanceVerified(ctx, srvE.ID, srvE.ID, Hello{Features: features}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return sess
	}

	// 只支持 chain_external_v1 的节点端：vless 拒绝
	old := open(FeatureOutboundGroup, FeatureChainExternal)
	if _, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: vless, Name: &nameV}); err == nil ||
		!strings.Contains(errFieldMsg(err), "不支持外部落地") {
		t.Fatalf("入口不支持多协议出站时应拒绝：%v", err)
	}
	old.Close(ErrSessionPeerGone)

	// 新版节点端：能加，文档里就是 vless 出站
	cur := open(FeatureChainExternal, FeatureOutboundProto)
	v, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: vless, Name: &nameV})
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: ss, Name: &nameS})
	if err != nil {
		t.Fatal(err)
	}
	outs := func() map[string]map[string]any {
		t.Helper()
		cfg, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srvE.ID})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(cdFindDoc(cfg[srvE.ID], entry.ID).JSON, &body); err != nil {
			t.Fatal(err)
		}
		out := map[string]map[string]any{}
		for _, o := range body["outbounds"].([]any) {
			om := o.(map[string]any)
			out[om["tag"].(string)] = om
		}
		return out
	}
	vTag, sTag := fmt.Sprintf("chain-%d", v.Code), fmt.Sprintf("chain-%d", s.Code)
	got := outs()
	if got[vTag]["type"] != "vless" || got[vTag]["settings"].(map[string]any)["uuid"] != "0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a" {
		t.Fatalf("vless 外部落地的出站不对：%v", got[vTag])
	}
	if g, _ := e.svc.GetChainGroup(ctx, gid); g.RouteNote != "" {
		t.Fatalf("支持时不该有原因：%q", g.RouteNote)
	}
	cur.Close(ErrSessionPeerGone)

	// 入口换回只支持 chain_external_v1 的版本：vless 成员跳过，ss 成员照常；后台组上有原因
	last := open(FeatureChainExternal)
	t.Cleanup(func() { last.Close(ErrSessionPeerGone) })
	got = outs()
	if _, has := got[vTag]; has {
		t.Fatalf("旧版入口不该下发 vless 外部落地：%v", got[vTag])
	}
	if got[sTag]["type"] != "shadowsocks" {
		t.Fatalf("ss 外部落地应照常下发：%v", got[sTag])
	}
	if g, _ := e.svc.GetChainGroup(ctx, gid); !strings.Contains(g.RouteNote, fmt.Sprintf("编号 %d", v.Code)) {
		t.Fatalf("后台应给出没下发的原因：%q", g.RouteNote)
	}
}
