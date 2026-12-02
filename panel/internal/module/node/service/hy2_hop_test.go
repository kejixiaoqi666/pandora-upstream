package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// 能力门：没装配会话层、服务器不在线、任一在线实例没报 hy2_hop 都算不支持；全部报了才支持。
// 这就是「节点端没升级之前跳跃端口不生效」的判定。
func TestHy2HopSupported(t *testing.T) {
	ctx := context.Background()
	if (&Service{}).hy2HopSupported(uuid.New()) {
		t.Fatal("没装配会话层不能算支持")
	}
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	svc := &Service{sessions: m}
	serverID := uuid.New()
	if svc.hy2HopSupported(serverID) {
		t.Fatal("不在线不能算支持")
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, serverID, Hello{Features: []string{FeatureUsersDelta, FeatureHy2Hop}}, nil); err != nil {
		t.Fatal(err)
	}
	if !svc.hy2HopSupported(serverID) {
		t.Fatal("报了 hy2_hop 的在线节点端应支持")
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, uuid.New(), Hello{Features: []string{FeatureUsersDelta}}, nil); err != nil {
		t.Fatal(err)
	}
	if svc.hy2HopSupported(serverID) {
		t.Fatal("有一个实例是旧节点端就不能算支持")
	}

	old := uuid.New()
	if _, err := m.OpenInstanceVerified(ctx, old, old, Hello{Features: []string{FeatureUsersDelta}}, nil); err != nil {
		t.Fatal(err)
	}
	if svc.hy2HopSupported(old) {
		t.Fatal("没报 hy2_hop 的旧节点端不能算支持")
	}
}

// 投放：不支持的服务器上的 hysteria2 去掉 hop_ports / hop_interval，支持的原样；别的字段不动。
func TestGateHy2Hop(t *testing.T) {
	okServer, oldServer := uuid.New(), uuid.New()
	cfg := `{"obfs":"x","hop_ports":"20000-20010","hop_interval":"30s"}`
	rows := []repo.DeliveryNodeRow{
		{ID: uuid.New(), ServerID: okServer, NodeType: "hysteria2", Port: 443, ProtocolConfig: cfg},
		{ID: uuid.New(), ServerID: oldServer, NodeType: "hysteria2", Port: 443, ProtocolConfig: cfg},
		{ID: uuid.New(), ServerID: oldServer, NodeType: "tuic", Port: 443, ProtocolConfig: `{"hop_ports":"1"}`},
	}
	if err := gateHy2Hop(rows, func(id uuid.UUID) bool { return id == okServer }); err != nil {
		t.Fatal(err)
	}
	if rows[0].ProtocolConfig != cfg {
		t.Fatalf("支持的服务器不该改: %s", rows[0].ProtocolConfig)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(rows[1].ProtocolConfig), &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["hop_ports"]; ok {
		t.Fatalf("旧节点端的服务器不能出跳跃端口: %v", got)
	}
	if _, ok := got["hop_interval"]; ok || got["obfs"] != "x" {
		t.Fatalf("只去掉跳跃两项: %v", got)
	}
	if rows[2].ProtocolConfig != `{"hop_ports":"1"}` {
		t.Fatal("别的协议不经这道门")
	}
}

// 中转只转发主端口：中转线不带跳跃端口，父节点的 Config 不被改。
func TestRelayDropsHy2Hop(t *testing.T) {
	parent := render.Node{Name: "p", Type: "hysteria2", Host: "a.example.com", Port: 443,
		Config: map[string]any{"hop_ports": "20000-20010", "hop_interval": "30s"}}
	child := relayRenderNode(parent, repo.DeliveryRelay{Name: "r", Host: "relay.example.com", Port: 8443})
	if _, ok := child.Config["hop_ports"]; ok {
		t.Fatalf("中转线带了跳跃端口: %v", child.Config)
	}
	if _, ok := child.Config["hop_interval"]; ok {
		t.Fatalf("中转线带了跳跃间隔: %v", child.Config)
	}
	if parent.Config["hop_ports"] != "20000-20010" {
		t.Fatal("父节点 Config 被改了")
	}
}

// 同机冲突：我的跳跃端口撞别人主端口（UDP）/ 别人的跳跃端口、我的主端口落在别人的跳跃端口上都算；TCP 主端口不算。
func TestHy2HopOverlap(t *testing.T) {
	hopper := repo.NodeUDPPortClaim{Name: "hy2-a", NodeType: "hysteria2", Port: 443, L4: "udp", ProtocolConfig: `{"hop_ports":"30000-30010"}`}
	udpMain := repo.NodeUDPPortClaim{Name: "tuic-b", NodeType: "tuic", Port: 20005, L4: "udp", ProtocolConfig: `{}`}
	tcpMain := repo.NodeUDPPortClaim{Name: "vless-c", NodeType: "vless", Port: 20006, L4: "tcp", ProtocolConfig: `{}`}
	cases := []struct {
		name   string
		claim  nodePortClaim
		rows   []repo.NodeUDPPortClaim
		holder string
		port   int
	}{
		{"跳跃撞 UDP 主端口", nodePortClaim{Port: 8443, L4: "udp", HopPorts: []int{20000, 20005}}, []repo.NodeUDPPortClaim{udpMain}, "tuic-b", 20005},
		{"跳跃撞别人的跳跃", nodePortClaim{Port: 8443, L4: "udp", HopPorts: []int{30010}}, []repo.NodeUDPPortClaim{hopper}, "hy2-a", 30010},
		{"主端口落在别人的跳跃上", nodePortClaim{Port: 30003, L4: "udp"}, []repo.NodeUDPPortClaim{hopper}, "hy2-a", 30003},
		{"TCP 主端口不冲突", nodePortClaim{Port: 8443, L4: "udp", HopPorts: []int{20006}}, []repo.NodeUDPPortClaim{tcpMain}, "", 0},
		{"不重叠", nodePortClaim{Port: 8443, L4: "udp", HopPorts: []int{40000}}, []repo.NodeUDPPortClaim{hopper, udpMain}, "", 0},
	}
	for _, c := range cases {
		holder, port, ok := hy2HopOverlap(c.claim, c.rows)
		if ok != (c.holder != "") || holder != c.holder || port != c.port {
			t.Fatalf("%s: holder=%q port=%d ok=%v", c.name, holder, port, ok)
		}
	}
}
