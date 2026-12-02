package service

// hysteria2 端口跳跃的保存路径（真库）：能力门与同机跳跃端口冲突。

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// hopConfig 是带跳跃端口的 hysteria2 协议配置。
func hopConfig(ports string) json.RawMessage {
	return json.RawMessage(`{"cert_path":"/etc/pandora-native/certs/t.pem","key_path":"/etc/pandora-native/certs/t.key","hop_ports":"` + ports + `","hop_interval":"30s"}`)
}

// hopSessions 给服务器挂一个在线会话，features 是节点端报的能力。
func hopSessions(t *testing.T, e *invEnv, serverID uuid.UUID, features ...string) {
	t.Helper()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	if _, err := m.OpenInstanceVerified(t.Context(), serverID, serverID, Hello{Features: features}, nil); err != nil {
		t.Fatal(err)
	}
	e.svc.UseSessions(m)
}

// 节点端没升级（没报 hy2_hop）或不在线：带跳跃端口的新建、修改都拒绝；不带跳跃端口照常。
func TestHy2HopNeedsNodeAgentFeature(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "hop-old")

	create := func(name string, port int, cfg json.RawMessage) error {
		_, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name(name), ServerID: &srv.ID, NodeType: "hysteria2",
			ServerHost: "203.0.113.10", ServerPort: port, ProtocolConfig: cfg})
		return err
	}
	ee := invWantCode(t, create("offline", 30443, hopConfig("30000-30010")), errs.ValidationFailed)
	if ee.Fields["protocol_config.hop_ports"] == "" {
		t.Fatalf("不在线应标在 hop_ports：%v", ee.Fields)
	}

	hopSessions(t, e, srv.ID, FeatureUsersDelta)
	ee = invWantCode(t, create("old-agent", 30443, hopConfig("30000-30010")), errs.ValidationFailed)
	if !strings.Contains(ee.Fields["protocol_config.hop_ports"], "升级节点端") {
		t.Fatalf("旧节点端应提示升级：%v", ee.Fields)
	}

	// 不带跳跃端口的照常建，之后改成带跳跃端口同样被拒
	n := e.hy2Node(t, ctx, srv.ID, "plain", 30444)
	_, err := e.svc.PatchNode(ctx, n.ID, NodePatch{RowVersion: n.RowVersion, ProtocolConfig: hopConfig("31000")})
	_ = invWantCode(t, err, errs.ValidationFailed)
}

// 节点端支持后：跳跃端口过保留表；与同机别的节点的主端口、跳跃端口冲突回 409，标在 hop_ports。
func TestHy2HopSameServerConflicts(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "hop-new")
	hopSessions(t, e, srv.ID, FeatureUsersDelta, FeatureHy2Hop)

	create := func(name string, port int, cfg json.RawMessage) (AdminNode, error) {
		return e.svc.CreateNode(ctx, NodeInput{Name: e.name(name), ServerID: &srv.ID, NodeType: "hysteria2",
			ServerHost: "203.0.113.10", ServerPort: port, ProtocolConfig: cfg})
	}
	a, err := create("a", 32443, hopConfig("32000-32010"))
	if err != nil {
		t.Fatalf("支持的节点端应能建：%v", err)
	}

	_, err = create("reserved", 32444, hopConfig("53"))
	ee := invWantCode(t, err, errs.ValidationFailed)
	if !strings.Contains(ee.Fields["protocol_config.hop_ports"], "53") {
		t.Fatalf("保留端口应标在 hop_ports：%v", ee.Fields)
	}

	_, err = create("hop-hop", 32445, hopConfig("32010-32020"))
	ee = invWantCode(t, err, errs.Conflict)
	if !strings.Contains(ee.Fields["protocol_config.hop_ports"], a.Name) {
		t.Fatalf("跳跃撞跳跃应写明占用者：%v", ee.Fields)
	}

	_, err = create("hop-main", 32446, hopConfig("32443"))
	_ = invWantCode(t, err, errs.Conflict)

	// 别的 UDP 节点的主端口落在 a 的跳跃端口上
	_, err = e.svc.CreateNode(ctx, NodeInput{Name: e.name("tuic"), ServerID: &srv.ID, NodeType: "hysteria2",
		ServerHost: "203.0.113.10", ServerPort: 32005, ProtocolConfig: json.RawMessage(invHy2Config)})
	_ = invWantCode(t, err, errs.Conflict)

	// TCP 节点用同一个端口不冲突
	e.node(t, ctx, srv.ID, "mieru", "mieru", 32005, `{"transport":"TCP"}`)

	// 不重叠的照常建；把它改成重叠的被拒
	b, err := create("b", 33443, hopConfig("33000-33010"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.PatchNode(ctx, b.ID, NodePatch{RowVersion: b.RowVersion, ProtocolConfig: hopConfig("32005")})
	_ = invWantCode(t, err, errs.Conflict)
}

// 换绑：带跳跃端口的节点不能绑到节点端没升级的服务器上。
func TestHy2HopBindNeedsFeature(t *testing.T) {
	e, ctx := newInvEnv(t)
	newSrv := e.server(t, ctx, "hop-bind-new")
	oldSrv := e.server(t, ctx, "hop-bind-old")
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	if _, err := m.OpenInstanceVerified(t.Context(), newSrv.ID, newSrv.ID, Hello{Features: []string{FeatureHy2Hop}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenInstanceVerified(t.Context(), oldSrv.ID, oldSrv.ID, Hello{Features: []string{FeatureUsersDelta}}, nil); err != nil {
		t.Fatal(err)
	}
	e.svc.UseSessions(m)

	n, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name("hop"), ServerID: &newSrv.ID, NodeType: "hysteria2",
		ServerHost: "203.0.113.10", ServerPort: 34443, ProtocolConfig: hopConfig("34000-34010")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.BindNode(ctx, n.ID, NodeBindInput{RowVersion: n.RowVersion, ServerID: oldSrv.ID})
	ee := invWantCode(t, err, errs.ValidationFailed)
	if ee.Fields["protocol_config.hop_ports"] == "" {
		t.Fatalf("应标在 hop_ports：%v", ee.Fields)
	}
}
