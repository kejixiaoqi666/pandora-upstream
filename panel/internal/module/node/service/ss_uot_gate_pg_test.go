package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// Shadowsocks UoT 的订阅门（经真实的 loadDeliverableNodes）：服务器每台在线机器都声明 ss_uot_v1 时线路带
// client_udp_over_tcp；混进旧机器、或服务器不在线时去掉这一项，节点照常出、别的字段不动。旧节点行为不变。
func TestSSUoTDeliveryGatePG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	g := e.dGroup(t, ctx)
	p := e.dPool(t, ctx, PoolActive, g)
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	nid := e.dNode(t, ctx, &p, srv, "active", 28388, "ss-uot")
	e.mustExec(t, ctx, `UPDATE nodes SET node_type = 'shadowsocks', protocol_config = '{"cipher":"aes-128-gcm","client_udp_over_tcp":true}'::jsonb WHERE id = ?`, nid)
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
	check := func(stage string, wantUoT bool) {
		t.Helper()
		nodes, err := e.svc.loadDeliverableNodes(ctx, v, &g)
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 1 {
			t.Fatalf("%s：节点应照常出，得到 %d 条", stage, len(nodes))
		}
		cfg := nodes[0].Config
		if _, has := cfg[ssUoTKey]; has != wantUoT {
			t.Fatalf("%s：client_udp_over_tcp 存在=%v，期望 %v：%v", stage, has, wantUoT, cfg)
		}
		if cfg["cipher"] == nil && cfg["method"] == nil {
			t.Fatalf("%s：去键不该动别的字段：%v", stage, cfg)
		}
	}

	check("服务器不在线", false)
	main := open(srv, FeatureSSUoT)
	check("全部支持", true)
	old := open(uuid.New(), FeatureUsersDelta)
	check("混进旧机器", false)
	old.Close(ErrSessionPeerGone)
	check("旧机器离线", true)
	main.Close(ErrSessionPeerGone)
	check("全部离线", false)
}
