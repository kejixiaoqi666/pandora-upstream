package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
)

// 节点总带宽的降级门：服务器每台在线机器都声明 bandwidth_limit_v1 时带着上限下发；混进旧机器时去掉这个键
// 照常下发（不记为跳过，否则全部机器都停掉这个入站），摘要对应实发字节；旧机器离线后恢复原摘要。
// 没设上限的节点不管能力怎么变，下发字节都不变（旧节点端行为不变）。存储配置始终不动。
func TestBandwidthLimitDowngradeNotSkipPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	sid := rtServer(t, ctx, e, "ready")
	limited := rtNode(t, ctx, e, sid, "active", 30444)
	plain := rtNode(t, ctx, e, sid, "active", 30445)
	if err := e.exec(ctx, `UPDATE nodes SET protocol_config = protocol_config || '{"bandwidth_limit_mbps":118}'::jsonb WHERE id = ?`, limited); err != nil {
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
	read := func(nid uuid.UUID, wantLimit bool) NodeConfigDoc {
		t.Helper()
		docs, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid})
		if err != nil {
			t.Fatal(err)
		}
		if sk, ok := skips[nid]; ok {
			t.Fatalf("节点不应跳过：%+v", sk)
		}
		doc := cdFindDoc(docs[sid], nid)
		if doc.NodeID != nid {
			t.Fatal("节点不在下发文档里")
		}
		var cfg map[string]any
		if err := json.Unmarshal(doc.JSON, &cfg); err != nil {
			t.Fatal(err)
		}
		if _, has := cfg[protocol.BandwidthLimitKey]; has != wantLimit {
			t.Fatalf("带上限=%v，期望 %v：%s", has, wantLimit, doc.JSON)
		}
		if wantLimit && cfg[protocol.BandwidthLimitKey] != float64(118) {
			t.Fatalf("上限取值不对：%s", doc.JSON)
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

	open(sid, FeatureBandwidthLimit)
	full := read(limited, true)
	plainFull := read(plain, false)

	old := open(uuid.New(), FeatureUsersDelta)
	if down := read(limited, false); down.SHA256 == full.SHA256 {
		t.Fatal("降级应改变期望摘要")
	}
	if got := read(plain, false); string(got.JSON) != string(plainFull.JSON) {
		t.Fatalf("没设上限的节点下发字节不该随能力变：%s / %s", got.JSON, plainFull.JSON)
	}

	old.Close(ErrSessionPeerGone)
	if back := read(limited, true); back.SHA256 != full.SHA256 {
		t.Fatal("旧机器离线后应恢复带上限的原摘要")
	}

	var stored string
	if err := e.row(ctx, `SELECT protocol_config->>'bandwidth_limit_mbps' FROM nodes WHERE id = ?`, limited).Scan(&stored); err != nil || stored != "118" {
		t.Fatalf("降级不得改变存储配置: %q %v", stored, err)
	}
}
