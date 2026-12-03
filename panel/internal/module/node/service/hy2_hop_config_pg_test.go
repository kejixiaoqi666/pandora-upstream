package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func TestHy2HopConfigDowngradeAndAckPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	sid := rtServer(t, ctx, e, "ready")
	nid := rtNode(t, ctx, e, sid, "active", 30443)
	if err := e.exec(ctx, `UPDATE nodes SET node_type = 'hysteria2', listen_l4 = 'udp', protocol_config = ?::jsonb WHERE id = ?`, string(hopConfig("30000-30002")), nid); err != nil {
		t.Fatal(err)
	}
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	open := func(instance uuid.UUID, features ...string) *Session {
		t.Helper()
		s, err := m.OpenInstanceVerified(ctx, sid, instance, Hello{Features: features}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close(ErrSessionPeerGone) })
		return s
	}
	if err := e.svc.repo.EnsureMainInstance(ctx, sid, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	open(sid, FeatureHy2Hop)
	read := func(wantHop bool) NodeConfigDoc {
		t.Helper()
		docs, err := e.svc.ServerConfigs(ctx, []uuid.UUID{sid})
		if err != nil {
			t.Fatal(err)
		}
		doc := cdFindDoc(docs[sid], nid)
		var cfg map[string]any
		if err := json.Unmarshal(doc.JSON, &cfg); err != nil {
			t.Fatal(err)
		}
		_, has := cfg["hop_ports"]
		if has != wantHop {
			t.Fatalf("hop_ports 存在=%v，期望 %v", has, wantHop)
		}
		if !wantHop && cfg["hop_interval"] != nil {
			t.Fatal("降级仍带 hop_interval")
		}
		sum := sha256.Sum256(doc.JSON)
		if doc.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("摘要未对应实发字节")
		}
		return doc
	}
	original := read(true)
	ack := func(sha string) {
		t.Helper()
		if err := e.svc.RecordConfigAck(withInstance(ctx, sid), sid, ConfigAck{NodeID: nid, SHA256: sha, Phase: ConfigSwitched}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	lag := func(want int64) {
		t.Helper()
		got, err := e.svc.ConfigLaggingCount(ctx)
		if err != nil || got != want {
			t.Fatalf("落后数=%d，期望%d，err=%v", got, want, err)
		}
		instances, err := e.svc.ServerInstances(ctx, sid)
		if err != nil || len(instances) != 1 {
			t.Fatalf("实例列表: %+v %v", instances, err)
		}
		summary := instances[0].Nodes
		if summary.Expected != 1 || summary.ConfigLagging != int(want) || summary.ConfigCurrent != 1-int(want) {
			t.Fatalf("实例期望摘要与回执未同步: %+v，期望落后%d", summary, want)
		}
	}
	ack(original.SHA256)
	lag(0)
	old := open(uuid.New(), FeatureUsersDelta)
	downgraded := read(false)
	if downgraded.SHA256 == original.SHA256 {
		t.Fatal("能力降级应改变期望摘要")
	}
	lag(1)
	// 混合实例时保存同样拒绝，不能只看主实例。
	_, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name("mixed-hop"), ServerID: &sid, NodeType: "hysteria2", ServerHost: "203.0.113.10", ServerPort: 31443, ProtocolConfig: hopConfig("31000")})
	_ = invWantCode(t, err, errs.ValidationFailed)
	ack(downgraded.SHA256)
	lag(0)
	old.Close(ErrSessionPeerGone)
	restored := read(true)
	if restored.SHA256 != original.SHA256 {
		t.Fatal("恢复能力应恢复原摘要")
	}
	lag(1)
	ack(restored.SHA256)
	lag(0)
	var stored string
	if err := e.row(ctx, `SELECT protocol_config->>'hop_ports' FROM nodes WHERE id = ?`, nid).Scan(&stored); err != nil || stored != "30000-30002" {
		t.Fatalf("过滤不得改变存储配置: %q %v", stored, err)
	}
}
