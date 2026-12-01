package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 出站组、出站源 IP、监听 IP 的下发门：服务器每台在线机器都声明了对应能力才下发用了它的节点；混进旧机器时
// 跳过这个节点并写原因（不是去键：去掉组旧节点端整份分流都变了，去掉源 IP / 监听 IP 管理员配的效果悄悄没了），
// 旧机器离线后照常下发、摘要与之前相同。没用这些功能的节点不管能力怎么变，下发字节都不变（旧节点端行为不变）。
// 存储配置始终不动。
func TestRoutingFeatureGatesSkipNotDropPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	sid := rtServer(t, ctx, e, "ready")
	grouped := rtNode(t, ctx, e, sid, "active", 30451)
	bound := rtNode(t, ctx, e, sid, "active", 30452)
	listening := rtNode(t, ctx, e, sid, "active", 30453)
	plain := rtNode(t, ctx, e, sid, "active", 30454)

	setRouting := func(nid uuid.UUID, in RoutingInput) {
		t.Helper()
		if _, err := e.svc.SetNodeRouting(ctx, nid, rtNodeVersion(t, ctx, e, nid), in); err != nil {
			t.Fatal(err)
		}
	}
	relay := RoutingOutbound{Tag: "r1", Type: "socks", Settings: json.RawMessage(`{"server":"192.0.2.1","server_port":1080}`)}
	boundOut := RoutingOutbound{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"192.0.2.10"}`)}
	setRouting(grouped, RoutingInput{Outbounds: []RoutingOutbound{relay, {Tag: "g", Type: "group", Settings: json.RawMessage(`{"members":["r1","direct"]}`)}}})
	setRouting(bound, RoutingInput{Outbounds: []RoutingOutbound{boundOut}, Routes: []RoutingRule{rule(`{"domain_suffix":["t.example"]}`, "d")}})
	// 没用这些功能的节点：带一个没人引用的、设了源 IP 的出站也算没用（旧节点端没有流量走它）
	setRouting(plain, RoutingInput{Outbounds: []RoutingOutbound{relay, boundOut}})
	if err := e.exec(ctx, `UPDATE nodes SET protocol_config = protocol_config || '{"listen_ip":"::ffff:192.0.2.11"}'::jsonb WHERE id = ?`, listening); err != nil {
		t.Fatal(err)
	}

	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, sid, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	open := func(instance uuid.UUID, features ...string) *Session {
		t.Helper()
		s, err := m.OpenInstanceVerified(ctx, sid, instance, Hello{Features: features}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close(ErrSessionPeerGone) })
		return s
	}
	type state struct {
		docs  map[uuid.UUID]NodeConfigDoc
		skips map[uuid.UUID]configSkip
	}
	read := func() state {
		t.Helper()
		docs, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid})
		if err != nil {
			t.Fatal(err)
		}
		st := state{docs: map[uuid.UUID]NodeConfigDoc{}, skips: skips}
		for _, d := range docs[sid] {
			sum := sha256.Sum256(d.JSON)
			if d.SHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("节点 %s 的摘要未对应实发字节", d.NodeID)
			}
			st.docs[d.NodeID] = d
		}
		return st
	}

	// 没有在线机器：三个用了新功能的节点都跳过，原因各自写明；没用的照发
	none := read()
	for nid, want := range map[uuid.UUID]string{grouped: nodeGroupUnsupportedMsg, bound: nodeSendThroughUnsupportedMsg, listening: nodeListenIPUnsupportedMsg} {
		if got := none.skips[nid].Reason; got != want {
			t.Fatalf("节点 %s 的跳过原因 %q，期望 %q", nid, got, want)
		}
	}
	if _, ok := none.docs[plain]; !ok {
		t.Fatal("没用新功能的节点应照常下发")
	}

	// 三个能力各自管各自：每次只缺一个，只跳过用了那一项的节点
	all := []string{FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP}
	for missing, nid := range map[string]uuid.UUID{FeatureOutboundGroup: grouped, FeatureSendThrough: bound, FeatureListenIP: listening} {
		var have []string
		for _, f := range all {
			if f != missing {
				have = append(have, f)
			}
		}
		partial := open(sid, have...)
		st := read()
		if len(st.skips) != 1 || st.skips[nid].Reason == "" {
			t.Fatalf("只缺 %s 时应只跳过用了它的节点 %s：%+v", missing, nid, st.skips)
		}
		partial.Close(ErrSessionPeerGone)
	}

	newMachine := open(sid, FeatureUsersDelta, FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP)
	full := read()
	if len(full.skips) != 0 {
		t.Fatalf("全部机器都支持时不该跳过：%+v", full.skips)
	}
	var cfg map[string]any
	if err := json.Unmarshal(full.docs[listening].JSON, &cfg); err != nil || cfg["listen_ip"] != "192.0.2.11" {
		t.Fatalf("listen_ip 应规范化后下发：%s", full.docs[listening].JSON)
	}
	if err := json.Unmarshal(full.docs[bound].JSON, &cfg); err != nil {
		t.Fatal(err)
	}
	if ob := cfg["outbounds"].([]any)[0].(map[string]any); ob["settings"].(map[string]any)["send_through"] != "192.0.2.10" {
		t.Fatalf("send_through 应原样下发：%s", full.docs[bound].JSON)
	}

	// 混进一台旧机器：用了新功能的跳过，没用的逐字节不变
	old := open(uuid.New(), FeatureUsersDelta)
	mixed := read()
	for _, nid := range []uuid.UUID{grouped, bound, listening} {
		if _, ok := mixed.skips[nid]; !ok {
			t.Fatalf("混进旧机器时节点 %s 应跳过", nid)
		}
	}
	if string(mixed.docs[plain].JSON) != string(full.docs[plain].JSON) || string(mixed.docs[plain].JSON) != string(none.docs[plain].JSON) {
		t.Fatal("没用新功能的节点下发字节不该随能力变")
	}

	old.Close(ErrSessionPeerGone)
	back := read()
	for _, nid := range []uuid.UUID{grouped, bound, listening} {
		if back.docs[nid].SHA256 != full.docs[nid].SHA256 {
			t.Fatalf("旧机器离线后节点 %s 应恢复原摘要", nid)
		}
	}

	// 组成员在别的范围被删掉（全局出站删了，组还指着它）：合并后成员不可用，下发前跳过并写原因
	g0, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGlobalRouting(ctx, g0.Revision, RoutingInput{Outbounds: []RoutingOutbound{{Tag: "gr", Type: "http", Settings: json.RawMessage(`{"server":"192.0.2.3","server_port":8080}`)}}}); err != nil {
		t.Fatal(err)
	}
	setRouting(grouped, RoutingInput{Outbounds: []RoutingOutbound{{Tag: "g", Type: "group", Settings: json.RawMessage(`{"members":["gr"]}`)}}})
	if sk, ok := read().skips[grouped]; ok {
		t.Fatalf("成员在全局里时应下发：%+v", sk)
	}
	g1, _ := e.svc.GetGlobalRouting(ctx)
	if _, err := e.svc.SetGlobalRouting(ctx, g1.Revision, RoutingInput{}); err != nil {
		t.Fatal(err)
	}
	if got := read().skips[grouped].Reason; got != nodeGroupInvalidMsg {
		t.Fatalf("成员被删后应跳过并写原因，得 %q", got)
	}
	newMachine.Close(ErrSessionPeerGone)

	var stored string
	if err := e.row(ctx, `SELECT protocol_config->>'listen_ip' FROM nodes WHERE id = ?`, listening).Scan(&stored); err != nil || stored != "::ffff:192.0.2.11" {
		t.Fatalf("门不得改变存储配置: %q %v", stored, err)
	}
}
