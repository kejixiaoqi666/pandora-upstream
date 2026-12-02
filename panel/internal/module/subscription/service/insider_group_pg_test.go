package service

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type fakeInsiderGroup struct {
	mu  sync.Mutex
	ids map[uuid.UUID]bool
}

func (f *fakeInsiderGroup) IsInsiderAccount(id uuid.UUID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ids[id]
}

func (f *fakeInsiderGroup) add(id uuid.UUID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids[id] = true
}

// 内鬼组账号拉订阅：线路数量与名字照旧，真地址与真代理 UUID 一个字不出；组外账号不受影响；DoH 的伪装域名也不会命中真地址。
func TestPullInsiderGetsFakeNodes(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	group := &fakeInsiderGroup{ids: map[uuid.UUID]bool{}}
	de.svc.UseInsiderGroup(group)
	const target = "clash"

	real, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token, Target: target})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(real.Body), "hk.example.test") || !strings.Contains(string(real.Body), sub.ProxyUUID.String()) {
		t.Fatal("组外账号应拿到真地址与真代理 UUID（否则下面的断言没有区分力）")
	}

	group.add(sub.UserID)
	fake, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token, Target: target})
	if err != nil {
		t.Fatal(err)
	}
	body := string(fake.Body)
	if strings.Contains(body, "hk.example.test") || strings.Contains(body, sub.ProxyUUID.String()) {
		t.Fatalf("内鬼组账号的订阅里不该有真地址或真代理 UUID：\n%s", body)
	}
	if !strings.Contains(body, "香港 01") {
		t.Fatalf("节点名要与真订阅一致：\n%s", body)
	}
	if fake.ContentDisposition != real.ContentDisposition || fake.Userinfo != real.Userinfo {
		t.Fatalf("配置名与用量头要与真订阅一致：%+v vs %+v", fake, real)
	}
	again, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token, Target: target})
	if err != nil || string(again.Body) != body {
		t.Fatalf("同账号两次拉取的假订阅应一致：%v", err)
	}
	// 真线路来源里的切片没被改（可能被进程内缓存共享）
	if de.nodes.nodes[0].Host != "hk.example.test" {
		t.Fatalf("克隆改了共享线路：%+v", de.nodes.nodes[0])
	}
}

// 入组时换节点身份：proxy_uuid 变、令牌不动（旧订阅链接继续有效）。
func TestRotateNodeIdentitiesKeepsToken(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	n, err := de.svc.RotateNodeIdentities(ctx, sub.UserID)
	if err != nil || n != 1 {
		t.Fatalf("换身份：%d %v", n, err)
	}
	var now string
	if err := de.env.row(ctx, `SELECT proxy_uuid::text FROM subscriptions WHERE id = ?`, sub.ID).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if now == sub.ProxyUUID.String() {
		t.Fatal("proxy_uuid 应换掉")
	}
	if _, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token}); err != nil {
		t.Fatalf("旧链接应继续有效：%v", err)
	}
}
