package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// fakeWatchSource 是订阅侧的假端口：subs 是全部订阅，pulled 是时间窗查询回的那几份。
type fakeWatchSource struct {
	subs   []WatchCandidate
	pulled []WatchCandidate
}

func (f *fakeWatchSource) PulledSubscriptions(_ context.Context, _, _ time.Time, limit int) ([]WatchCandidate, error) {
	if len(f.pulled) > limit {
		return f.pulled[:limit], nil
	}
	return f.pulled, nil
}

func (f *fakeWatchSource) SubscriptionsByUID(_ context.Context, uids []int64) ([]WatchCandidate, error) {
	var out []WatchCandidate
	for _, u := range uids {
		for _, s := range f.subs {
			if s.UID == u {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func (f *fakeWatchSource) SubscriptionsByID(_ context.Context, ids []uuid.UUID) ([]WatchCandidate, error) {
	var out []WatchCandidate
	for _, id := range ids {
		for _, s := range f.subs {
			if s.SubscriptionID == id {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

type watchEnv struct {
	*pgEnv
	src *fakeWatchSource
	sw  *fakeSwitches
	rot *fakeRotator
}

func newWatchEnv(t *testing.T) *watchEnv {
	t.Helper()
	e := &watchEnv{pgEnv: newPGEnv(t), src: &fakeWatchSource{}, sw: &fakeSwitches{on: true}, rot: &fakeRotator{}}
	e.svc.UseSwitches(e.sw)
	e.svc.UseWatchSource(e.src)
	e.svc.UseNodeIdentityRotator(e.rot)
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	return e
}

// sub 造一份订阅（属主是新用户），订阅号 uid。
func (e *watchEnv) sub(email string, uid int64, reseller bool) WatchCandidate {
	c := WatchCandidate{SubscriptionID: uuid.New(), UserID: e.user(email), UID: uid, Reseller: reseller}
	e.src.subs = append(e.src.subs, c)
	return c
}

// 建组、配诱饵、按订阅号入组：组内订阅命中真地址时拿到诱饵，组外的和没配的地址不变；放回后拿回真地址。
func TestWatchGroupBaitLifecyclePG(t *testing.T) {
	e := newWatchEnv(t)
	a := e.sub("a@example.test", 10001, false)
	b := e.sub("b@example.test", 15001, false)
	g, err := e.svc.CreateWatchGroup(e.ctx, WatchGroupInput{Name: "台湾-1"})
	if err != nil {
		t.Fatal(err)
	}
	// 重名由库里唯一索引拒绝；测试连接是一个大事务，包一层保存点免得后面的语句被中止
	conn := testkit.DB(t).Conn(e.ctx)
	if err := conn.Exec("SAVEPOINT dup").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateWatchGroup(e.ctx, WatchGroupInput{Name: "台湾-1"}); err == nil {
		t.Fatal("开着的组不该重名")
	}
	if err := conn.Exec("ROLLBACK TO SAVEPOINT dup").Error; err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetWatchBaits(e.ctx, g.ID, []WatchBaitInput{{RealHost: "TW.example.test", BaitHost: "bait1.example.test", BaitPort: 8443}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetWatchBaits(e.ctx, g.ID, []WatchBaitInput{{RealHost: "x.example.test", BaitHost: "x.example.test"}}); err == nil {
		t.Fatal("诱饵不能等于真地址")
	}
	res, err := e.svc.AddWatchMembers(e.ctx, g.ID, WatchMembersInput{UIDs: []int64{10001, 99999}, Reason: "换域名后再次被墙"})
	if err != nil || res.Joined != 1 || len(res.NotFound) != 1 || res.NotFound[0] != 99999 {
		t.Fatalf("入组：%+v %v", res, err)
	}
	if host, port, ok := e.svc.WatchBait(a.SubscriptionID, "tw.example.test"); !ok || host != "bait1.example.test" || port != 8443 {
		t.Fatalf("组内订阅应拿到诱饵：%q %d %v", host, port, ok)
	}
	if _, _, ok := e.svc.WatchBait(a.SubscriptionID, "jp.example.test"); ok {
		t.Fatal("没配诱饵的地址不该换")
	}
	if _, _, ok := e.svc.WatchBait(b.SubscriptionID, "tw.example.test"); ok {
		t.Fatal("组外订阅不该换")
	}
	// 重复入组：不再追加事件
	res, err = e.svc.AddWatchMembers(e.ctx, g.ID, WatchMembersInput{SubscriptionIDs: []uuid.UUID{a.SubscriptionID}})
	if err != nil || res.Unchanged != 1 || res.Joined != 0 {
		t.Fatalf("重复入组：%+v %v", res, err)
	}
	ms, err := e.svc.ListWatchMembers(e.ctx, g.ID)
	if err != nil || len(ms) != 1 || ms[0].UID != 10001 || ms[0].Email != "a@example.test" || ms[0].Reason != "换域名后再次被墙" {
		t.Fatalf("成员：%+v %v", ms, err)
	}
	if err := e.svc.CloseWatchGroup(e.ctx, g.ID); err == nil {
		t.Fatal("还有成员的组不能关")
	}
	// 开关关着：不下发诱饵、不能入组；放回照常
	e.sw.on = false
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := e.svc.WatchBait(a.SubscriptionID, "tw.example.test"); ok {
		t.Fatal("开关关着不该下发诱饵")
	}
	if _, err := e.svc.AddWatchMembers(e.ctx, g.ID, WatchMembersInput{UIDs: []int64{15001}}); err == nil {
		t.Fatal("开关关着不能入组")
	}
	n, err := e.svc.ReleaseWatchMembers(e.ctx, []uuid.UUID{a.SubscriptionID, b.SubscriptionID}, "正常用户")
	if err != nil || n != 1 {
		t.Fatalf("放回：%d %v", n, err)
	}
	e.sw.on = true
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := e.svc.WatchBait(a.SubscriptionID, "tw.example.test"); ok {
		t.Fatal("放回后不该再换")
	}
	if err := e.svc.CloseWatchGroup(e.ctx, g.ID); err != nil {
		t.Fatalf("空组应能关：%v", err)
	}
	groups, err := e.svc.ListWatchGroups(e.ctx, false)
	if err != nil || len(groups) != 0 {
		t.Fatalf("关掉的组不该再列：%+v %v", groups, err)
	}
	// 事件只追加：库里拒绝改与删；组只能关不能删
	for _, sql := range []string{"DELETE FROM guard_watch_member_events", "UPDATE guard_watch_member_events SET reason = 'x'", "DELETE FROM guard_watch_groups"} {
		if err := conn.Exec("SAVEPOINT wg").Error; err != nil {
			t.Fatal(err)
		}
		if conn.Exec(sql).Error == nil {
			t.Fatalf("%s 应被拒绝", sql)
		}
		if err := conn.Exec("ROLLBACK TO SAVEPOINT wg").Error; err != nil {
			t.Fatal(err)
		}
	}
}

// 均分：窗口内的订阅（内鬼组账号除外）随机分进 N 个新组，各组人数最多差 1；在别的组的换过来；换组后拿新组的诱饵。
func TestWatchGroupSplitPG(t *testing.T) {
	e := newWatchEnv(t)
	old, err := e.svc.CreateWatchGroup(e.ctx, WatchGroupInput{Name: "旧组"})
	if err != nil {
		t.Fatal(err)
	}
	var subs []WatchCandidate
	for i := 0; i < 7; i++ {
		subs = append(subs, e.sub(uuid.NewString()[:8]+"@example.test", int64(100+i), false))
	}
	insider := e.sub("insider@example.test", 200, false)
	if _, err := e.svc.AddInsiderAccount(e.ctx, insider.UserID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddWatchMembers(e.ctx, old.ID, WatchMembersInput{SubscriptionIDs: []uuid.UUID{subs[0].SubscriptionID}}); err != nil {
		t.Fatal(err)
	}
	e.src.pulled = append(append([]WatchCandidate{}, subs...), insider)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	res, err := e.svc.SplitWatchWindow(e.ctx, WatchSplitInput{From: from, To: from.Add(48 * time.Hour), Groups: 3, NamePrefix: "12-01 台湾", Reason: "第二次被墙"})
	if err != nil || len(res.Groups) != 3 || res.SkippedInsider != 1 {
		t.Fatalf("均分：%+v %v", res, err)
	}
	total := 0
	for _, g := range res.Groups {
		if g.Members < 2 || g.Members > 3 {
			t.Fatalf("各组人数应在 2–3：%+v", res.Groups)
		}
		total += g.Members
	}
	if total != 7 || res.Groups[0].Name != "12-01 台湾-1" {
		t.Fatalf("总数或名称不对：%+v", res.Groups)
	}
	if ms, _ := e.svc.ListWatchMembers(e.ctx, old.ID); len(ms) != 0 {
		t.Fatalf("旧组的订阅应换到新组：%+v", ms)
	}
	// 每组配不同诱饵，组内订阅拿各自组的
	for i, g := range res.Groups {
		if err := e.svc.SetWatchBaits(e.ctx, g.ID, []WatchBaitInput{{RealHost: "tw.example.test", BaitHost: []string{"b1.example.test", "b2.example.test", "b3.example.test"}[i]}}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]int{}
	for _, s := range subs {
		host, _, ok := e.svc.WatchBait(s.SubscriptionID, "tw.example.test")
		if !ok {
			t.Fatalf("订阅 %d 应拿到诱饵", s.UID)
		}
		seen[host]++
	}
	if len(seen) != 3 {
		t.Fatalf("三组应各有自己的诱饵：%v", seen)
	}
	if _, _, ok := e.svc.WatchBait(insider.SubscriptionID, "tw.example.test"); ok {
		t.Fatal("内鬼组账号不该入观察组")
	}
	if _, err := e.svc.SplitWatchWindow(e.ctx, WatchSplitInput{From: from, To: from.Add(40 * 24 * time.Hour), Groups: 2, NamePrefix: "x"}); err == nil {
		t.Fatal("时间窗超过 31 天应拒绝")
	}
}

// 升内鬼组：属主账号进内鬼组（换节点身份），订阅移出观察组；分销订阅拒绝。
func TestWatchGroupPromotePG(t *testing.T) {
	e := newWatchEnv(t)
	g, err := e.svc.CreateWatchGroup(e.ctx, WatchGroupInput{Name: "嫌疑"})
	if err != nil {
		t.Fatal(err)
	}
	mole := e.sub("mole@example.test", 300, false)
	shop := e.sub("shop@example.test", 301, true)
	if _, err := e.svc.AddWatchMembers(e.ctx, g.ID, WatchMembersInput{UIDs: []int64{300, 301}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PromoteWatchMembers(e.ctx, []uuid.UUID{shop.SubscriptionID}, ""); err == nil {
		t.Fatal("分销订阅不能整号升内鬼组")
	}
	res, err := e.svc.PromoteWatchMembers(e.ctx, []uuid.UUID{mole.SubscriptionID}, "诱饵被封")
	if err != nil || res.Accounts != 1 || res.Released != 1 || !e.svc.IsInsiderAccount(mole.UserID) || len(e.rot.calls) != 1 {
		t.Fatalf("升内鬼组：%+v %v 内鬼=%v", res, err, e.svc.IsInsiderAccount(mole.UserID))
	}
	ms, err := e.svc.ListWatchMembers(e.ctx, g.ID)
	if err != nil || len(ms) != 1 || ms[0].UID != 301 {
		t.Fatalf("只剩分销订阅：%+v %v", ms, err)
	}
}
