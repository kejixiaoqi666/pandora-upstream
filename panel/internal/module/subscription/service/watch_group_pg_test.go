package service

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// fakeWatchGroups 照 security 的 WatchBait 口径：开关关着一律没有；订阅在组里且这个真地址配了诱饵才换。
type fakeWatchGroups struct {
	mu     sync.Mutex
	on     bool
	member map[uuid.UUID]string // 订阅 → 诱饵地址（只配 hk.example.test 这一条真地址）
}

func (f *fakeWatchGroups) WatchBait(sub uuid.UUID, host string) (string, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bait, ok := f.member[sub]
	if !f.on || !ok || host != "hk.example.test" {
		return "", 0, false
	}
	return bait, 0, true
}

func (f *fakeWatchGroups) set(on bool, sub uuid.UUID, bait string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = on
	if bait == "" {
		delete(f.member, sub)
	} else {
		f.member[sub] = bait
	}
}

// 经 Pull 走 deliverableNodes：组内订阅拿到诱饵、组外拿真地址、内鬼组优先（不吃诱饵）、开关关着拿真地址；
// 共享线路不被改。
func TestPullWatchGroupBait(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	insiders := &fakeInsiderGroupSNI{fakeInsiderGroup: fakeInsiderGroup{ids: map[uuid.UUID]bool{}}}
	watch := &fakeWatchGroups{member: map[uuid.UUID]string{}}
	de.svc.UseInsiderGroup(insiders)
	de.svc.UseWatchGroups(watch)
	const bait = "198.51.100.77"
	body := func() string {
		t.Helper()
		res, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token, Target: "clash"})
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Body)
	}
	realHost := func(b string) bool { return strings.Contains(b, `server: "hk.example.test"`) }

	// 组外：真地址
	if b := body(); !realHost(b) || strings.Contains(b, bait) {
		t.Fatalf("组外订阅应拿真地址：\n%s", b)
	}
	// 别的订阅在组里：本订阅照旧
	watch.set(true, uuid.New(), bait)
	if b := body(); !realHost(b) || strings.Contains(b, bait) {
		t.Fatalf("别的订阅入组不该影响本订阅：\n%s", b)
	}
	// 本订阅入组：连接地址换成诱饵，server 不再是真地址
	watch.set(true, sub.ID, bait)
	b := body()
	if !strings.Contains(b, `server: "`+bait+`"`) || realHost(b) {
		t.Fatalf("组内订阅应拿诱饵地址：\n%s", b)
	}
	if !strings.Contains(b, "香港 01") || !strings.Contains(b, sub.ProxyUUID.String()) {
		t.Fatalf("诱饵只换地址，名字与代理 UUID 不变：\n%s", b)
	}
	// 开关关着：真地址
	watch.set(false, sub.ID, bait)
	if b := body(); !realHost(b) || strings.Contains(b, bait) {
		t.Fatalf("开关关着应拿真地址：\n%s", b)
	}
	// 内鬼组优先：开关开着、在组里，也不吃诱饵。假线路模式下拿假线路（既无诱饵也无真地址）
	watch.set(true, sub.ID, bait)
	insiders.add(sub.UserID)
	if b := body(); strings.Contains(b, bait) || realHost(b) {
		t.Fatalf("内鬼组账号不该拿诱饵：\n%s", b)
	}
	// 专用 SNI 模式下内鬼拿真线路：仍是真地址，不是诱饵
	insiders.sni = true
	if b := body(); strings.Contains(b, bait) || !realHost(b) {
		t.Fatalf("专用 SNI 模式的内鬼组账号应拿真地址、不吃诱饵：\n%s", b)
	}
	if de.nodes.nodes[0].Host != "hk.example.test" {
		t.Fatalf("诱饵改了共享线路：%+v", de.nodes.nodes[0])
	}
}
