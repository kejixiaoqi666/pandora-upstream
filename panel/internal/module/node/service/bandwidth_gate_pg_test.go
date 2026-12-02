package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 12-01 线上故障回归：服务器混着不支持节点总带宽的机器时，设了上限的节点照常下发（去掉上限键、摘要对应实发字节），
// 不能记为跳过——跳过会让全部机器停掉这个入站。全部机器都支持时带着上限下发。
func TestBandwidthLimitDowngradeNotSkipPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	sid := rtServer(t, ctx, e, "ready")
	nid := rtNode(t, ctx, e, sid, "active", 30444)
	if err := e.exec(ctx, `UPDATE nodes SET protocol_config = protocol_config || '{"bandwidth_limit_mbps":118}'::jsonb WHERE id = ?`, nid); err != nil {
		t.Fatal(err)
	}
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, sid, "", time.Now()); err != nil {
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
	open(sid, FeatureBandwidthLimit)
	read := func(wantLimit bool) NodeConfigDoc {
		t.Helper()
		docs, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid})
		if err != nil {
			t.Fatal(err)
		}
		if sk, ok := skips[nid]; ok {
			t.Fatalf("设了总带宽的节点不应跳过：%+v", sk)
		}
		doc := cdFindDoc(docs[sid], nid)
		if doc.NodeID != nid {
			t.Fatal("节点不在下发文档里")
		}
		if got := docUsesBandwidthLimit(doc.JSON); got != wantLimit {
			t.Fatalf("带上限=%v，期望 %v", got, wantLimit)
		}
		var cfg map[string]any
		if err := json.Unmarshal(doc.JSON, &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg["flow"] != "xtls-rprx-vision" {
			t.Fatalf("去键不应动其他字段：%s", doc.JSON)
		}
		sum := sha256.Sum256(doc.JSON)
		if doc.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("摘要未对应实发字节")
		}
		return doc
	}
	full := read(true)
	old := open(uuid.New(), FeatureUsersDelta)
	if down := read(false); down.SHA256 == full.SHA256 {
		t.Fatal("降级应改变期望摘要")
	}
	old.Close(ErrSessionPeerGone)
	if back := read(true); back.SHA256 != full.SHA256 {
		t.Fatal("旧机器离线后应恢复带上限的原摘要")
	}
}
