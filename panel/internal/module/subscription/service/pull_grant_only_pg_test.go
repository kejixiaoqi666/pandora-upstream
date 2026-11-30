package service

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestPullGrantOnlyPG：订阅过期（含续费窗口已关）但绑着有效独立节点授权时，原链接照常拉、只带 GrantOnly 查线路；
// 授权收回后回到原判定（窗口内是到期提示，窗口关了伪装 404）。
func TestPullGrantOnlyPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	de.svc.UseGrantNodes(gn)
	node := grantNode(t, de.env, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	exp := time.Now().Add(24 * time.Hour)
	g, err := de.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: user, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	last := func() NodeQuery {
		de.nodes.mu.Lock()
		defer de.nodes.mu.Unlock()
		return de.nodes.queries[len(de.nodes.queries)-1]
	}

	// 生效中的订阅：照常，不是 GrantOnly
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || last().GrantOnly {
		t.Fatalf("生效中应照常拉：%+v %v grantOnly=%v", res.Expired, err, last().GrantOnly)
	}

	// 订阅过期、窗口还开：有授权 → 正常下发，只给授权节点
	de.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 day' WHERE id = ?`, sub.ID)
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || !last().GrantOnly {
		t.Fatalf("过期但有授权应正常下发且 GrantOnly：expired=%v err=%v grantOnly=%v", res.Expired, err, last().GrantOnly)
	}

	// 续费窗口已关：有授权照样下发
	de.exec(t, ctx, `UPDATE subscriptions SET renewal_closed_at = now() WHERE id = ?`, sub.ID)
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || !last().GrantOnly {
		t.Fatalf("窗口已关但有授权应正常下发：expired=%v err=%v", res.Expired, err)
	}

	// 授权收回：窗口关了，回到伪装 404
	if err := de.svc.RevokeNodeGrant(admin, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("授权收回、窗口已关应拒绝，得 %v", err)
	}
}
