package service

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	accessrepo "github.com/aegispanel/aegis/internal/module/access/repo"
	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/google/uuid"
)

// 被出站组、源 IP、监听 IP、app_protocol（嗅探）的门跳过的节点（节点端不起这个入站）也不进订阅，同三协议门；经真实的 loadDeliverableNodes。
// 每个阶段同一份数据、同一组在线会话下，订阅里少掉的节点集合必须等于下发跳过的集合（serverConfigsWithSkips）：
// 包括与能力无关的组成员不可用（合并后成员被删、两个范围给同一成员配了不同检查地址），机器全升级了也不能进订阅；
// 以及分流用了规则集（geoip / geosite）而服务器缺 rule_sets_v1 的。规则集数据还没备好的（暂缓下发，Hold）节点照旧跑旧配置，留在订阅里。
// 规则带审计名（routes[].audit）不是门：旧节点端忽略这个键，哪个阶段都照发、留在订阅里。
func TestRoutingFeatureGatesLeaveSubscriptionPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	g := e.dGroup(t, ctx)
	p := e.dPool(t, ctx, PoolActive, g)
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	names := map[uuid.UUID]string{}
	node := func(port int, name string) uuid.UUID {
		id := e.dNode(t, ctx, &p, srv, "active", port, name)
		names[id] = name
		return id
	}
	grouped := node(28451, "grouped")
	bound := node(28452, "bound")
	listening := node(28453, "listening")
	node(28454, "plain")
	unref := node(28455, "unref-send-through")
	badGroup := node(28456, "member-deleted")
	probeClash := node(28457, "probe-clash")
	ruleSetUser := node(28458, "geoip-rule")
	ruleSetPending := node(28459, "geoip-pending")
	audited := node(28460, "audited")
	d := testkit.DB(t)
	e.svc.UseAudit(accesssvc.New(accessrepo.New(d), tx.NewManager(d)))
	sniffing := node(28461, "app-protocol")
	// private 是固定规则集，不要城市库；cn 走桩，一直「还在计算」，下发时是暂缓（Hold）
	e.svc.UseGeoIPSets(&fakeGeoSets{})
	e.mustExec(t, ctx, `UPDATE nodes SET protocol_config = protocol_config || '{"listen_ip":"192.0.2.11"}'::jsonb WHERE id = ?`, listening)
	setRouting := func(nid uuid.UUID, in RoutingInput) {
		t.Helper()
		var version int64
		if err := e.row(ctx, `SELECT row_version FROM nodes WHERE id = ?`, nid).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.SetNodeRouting(ctx, nid, version, in); err != nil {
			t.Fatal(err)
		}
	}
	relay := RoutingOutbound{Tag: "r1", Type: "socks", Settings: json.RawMessage(`{"server":"192.0.2.1","server_port":1080}`)}
	bindDirect := RoutingOutbound{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"192.0.2.10"}`)}
	setRouting(grouped, RoutingInput{Outbounds: []RoutingOutbound{relay, {Tag: "g", Type: "group", Settings: json.RawMessage(`{"members":["r1","direct"]}`)}}})
	setRouting(bound, RoutingInput{Outbounds: []RoutingOutbound{bindDirect}, Routes: []RoutingRule{rule(`{"domain_suffix":["t.example"]}`, "d")}})
	// 没人引用的源 IP 出站不算用了源 IP：哪个阶段都照发
	setRouting(unref, RoutingInput{Outbounds: []RoutingOutbound{bindDirect}})
	setRouting(ruleSetUser, RoutingInput{Routes: []RoutingRule{rule(`{"geoip":["private"]}`, "block")}})
	setRouting(ruleSetPending, RoutingInput{Routes: []RoutingRule{rule(`{"geoip":["cn"]}`, "block")}})
	setRouting(audited, RoutingInput{Routes: []RoutingRule{auditRule(`{"domain_suffix":["a.example"]}`, "block", "gate-audit")}})
	setRouting(sniffing, RoutingInput{Routes: []RoutingRule{rule(`{"app_protocol":["bittorrent"]}`, "block")}})

	// 组成员在全局里，之后全局把它删了：合并后成员不可用
	g0, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGlobalRouting(ctx, g0.Revision, RoutingInput{Outbounds: []RoutingOutbound{{Tag: "gr", Type: "http", Settings: json.RawMessage(`{"server":"192.0.2.3","server_port":8080}`)}}}); err != nil {
		t.Fatal(err)
	}
	setRouting(badGroup, RoutingInput{Outbounds: []RoutingOutbound{{Tag: "g", Type: "group", Settings: json.RawMessage(`{"members":["gr"]}`)}}})
	g1, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGlobalRouting(ctx, g1.Revision, RoutingInput{}); err != nil {
		t.Fatal(err)
	}

	// 路由组与节点自己各有一个组，共用成员 r1、检查地址不同：各自保存都过，合并后不可用
	rg, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: "probe-clash-" + uuid.NewString()[:8]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGroupRouting(ctx, rg.ID, rg.RowVersion, RoutingInput{Outbounds: []RoutingOutbound{relay,
		{Tag: "ga", Type: "group", Settings: json.RawMessage(`{"members":["r1"],"probe_url":"http://probe.example/204"}`)}}}); err != nil {
		t.Fatal(err)
	}
	var pv int64
	if err := e.row(ctx, `SELECT row_version FROM nodes WHERE id = ?`, probeClash).Scan(&pv); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetNodeRouteGroups(ctx, probeClash, pv, []uuid.UUID{rg.ID}); err != nil {
		t.Fatal(err)
	}
	setRouting(probeClash, RoutingInput{Outbounds: []RoutingOutbound{{Tag: "gb", Type: "group", Settings: json.RawMessage(`{"members":["r1"]}`)}}})
	v := e.dVersion(t, ctx, nil, nil, p)

	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, srv, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	open := func(instance uuid.UUID, features ...string) *Session {
		t.Helper()
		s, err := m.OpenInstanceVerified(ctx, srv, instance, Hello{Features: features}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close(ErrSessionPeerGone) })
		return s
	}
	check := func(stage string, want ...string) {
		t.Helper()
		nodes, err := e.svc.loadDeliverableNodes(ctx, v, &g)
		if err != nil {
			t.Fatal(err)
		}
		inSub := map[string]bool{}
		var got []string
		for _, n := range nodes {
			got = append(got, n.Name)
			inSub[n.Name] = true
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s：订阅里的节点 %v，期望 %v", stage, got, want)
		}
		_, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{srv})
		if err != nil {
			t.Fatal(err)
		}
		var skipped, missing []string
		for id, name := range names {
			// 暂缓（Hold）不算跳过：节点照旧跑现有配置
			if sk, ok := skips[id]; ok && !sk.Hold {
				skipped = append(skipped, name)
			}
			if !inSub[name] {
				missing = append(missing, name)
			}
		}
		slices.Sort(skipped)
		slices.Sort(missing)
		if !slices.Equal(skipped, missing) {
			t.Errorf("%s：下发跳过 %v，订阅缺少 %v，两者应相同（暂缓不算跳过）", stage, skipped, missing)
		}
	}

	all := []string{FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP, FeatureRuleSets, FeatureSniff}
	full := open(srv, all...)
	check("全部支持", "app-protocol", "bound", "geoip-pending", "geoip-rule", "grouped", "listening", "plain", "unref-send-through", "audited")
	old := open(uuid.New(), FeatureUsersDelta)
	check("混进旧机器", "plain", "unref-send-through", "audited")
	old.Close(ErrSessionPeerGone)
	check("旧机器离线", "app-protocol", "bound", "geoip-pending", "geoip-rule", "grouped", "listening", "plain", "unref-send-through", "audited")
	// 只缺一个能力：只去掉用了那一项的节点
	for _, tc := range []struct {
		lack string
		want []string
	}{
		{FeatureOutboundGroup, []string{"app-protocol", "audited", "bound", "geoip-pending", "geoip-rule", "listening", "plain", "unref-send-through"}},
		{FeatureSendThrough, []string{"app-protocol", "audited", "geoip-pending", "geoip-rule", "grouped", "listening", "plain", "unref-send-through"}},
		{FeatureListenIP, []string{"app-protocol", "audited", "bound", "geoip-pending", "geoip-rule", "grouped", "plain", "unref-send-through"}},
		{FeatureRuleSets, []string{"app-protocol", "audited", "bound", "grouped", "listening", "plain", "unref-send-through"}},
		{FeatureSniff, []string{"audited", "bound", "geoip-pending", "geoip-rule", "grouped", "listening", "plain", "unref-send-through"}},
	} {
		have := slices.DeleteFunc(slices.Clone(all), func(f string) bool { return f == tc.lack })
		s := open(uuid.New(), have...)
		check("另一台缺 "+tc.lack, tc.want...)
		s.Close(ErrSessionPeerGone)
	}
	full.Close(ErrSessionPeerGone)
}
