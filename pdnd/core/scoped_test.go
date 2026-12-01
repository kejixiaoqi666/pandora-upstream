package core

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/access"
)

// recordingCore 是按 tag 记账的假内核，同时记下收到的每个 tag，用来检查视图加前缀的方式。
type recordingCore struct {
	mu       sync.Mutex
	inbounds map[string]*InboundConfig
	users    map[string][]User
	traffic  map[string][]UserTraffic
	online   map[string]map[int64][]string
	owners   map[string][2]string
	certTags []string
	// groupTags 是 GroupHealth 被问到的 tag。
	groupTags []string
	closed    bool
	started   bool
}

func newRecordingCore() *recordingCore {
	return &recordingCore{
		inbounds: map[string]*InboundConfig{}, users: map[string][]User{},
		traffic: map[string][]UserTraffic{}, online: map[string]map[int64][]string{},
		owners: map[string][2]string{},
	}
}

func (c *recordingCore) Type() string                { return "recording" }
func (c *recordingCore) Start(context.Context) error { c.started = true; return nil }
func (c *recordingCore) Close() error                { c.closed = true; return nil }
func (c *recordingCore) ApplyInbound(cfg *InboundConfig, _ *Routing) error {
	return c.ApplyInboundWithUsers(cfg, nil, nil)
}
func (c *recordingCore) ApplyInboundWithUsers(cfg *InboundConfig, _ *Routing, users []User) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	clone := *cfg
	c.inbounds[cfg.Tag] = &clone
	c.users[cfg.Tag] = append([]User(nil), users...)
	return nil
}
func (c *recordingCore) DelInbound(tag string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inbounds, tag)
	delete(c.users, tag)
	return nil
}
func (c *recordingCore) AddUsers(tag string, users []User) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inbounds[tag] == nil {
		return errors.New("no inbound " + tag)
	}
	c.users[tag] = append(c.users[tag], users...)
	return nil
}
func (c *recordingCore) UpsertUsers(tag string, users []User) error { return c.AddUsers(tag, users) }
func (c *recordingCore) DelUsers(tag string, uuids []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := c.users[tag][:0]
	for _, u := range c.users[tag] {
		drop := false
		for _, id := range uuids {
			drop = drop || id == u.UUID
		}
		if !drop {
			keep = append(keep, u)
		}
	}
	c.users[tag] = keep
	return nil
}
func (c *recordingCore) GetTraffic(tag string) ([]UserTraffic, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.traffic[tag]
	delete(c.traffic, tag)
	return out, nil
}
func (c *recordingCore) OnlineIPs(tag string) map[int64][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online[tag]
}
func (c *recordingCore) SetRouting(tag string, r *Routing) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inbounds[tag] == nil {
		return errors.New("not published")
	}
	return nil
}
func (c *recordingCore) InboundReady(tag string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inbounds[tag] == nil {
		return errors.New("not published")
	}
	return nil
}
func (c *recordingCore) SetInboundOwner(tag, scope, nodeID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.owners[tag] = [2]string{scope, nodeID}
}

func (c *recordingCore) InboundCertNotAfter(tag string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.certTags = append(c.certTags, tag)
	return time.Time{}, false
}

func (c *recordingCore) GroupHealth(tag string) []GroupMemberHealth {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groupTags = append(c.groupTags, tag)
	return nil
}

func (c *recordingCore) tags() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for tag := range c.inbounds {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

func TestTagScopePrefixShapeAndStability(t *testing.T) {
	a := TagScopePrefix("server-a")
	if len(a) != TagScopeLen || !strings.HasSuffix(a, "/") {
		t.Fatalf("前缀 %q 的形状不对（应为 %d 位，以 / 结尾）", a, TagScopeLen)
	}
	if a != TagScopePrefix("server-a") {
		t.Fatal("同一个身份的前缀必须稳定")
	}
	if a == TagScopePrefix("server-b") {
		t.Fatal("不同身份的前缀撞了")
	}
}

// 两个面板用同一个节点 id：内核里是两个入站，各管各的，互相替换不了。
func TestScopedCoreKeepsPanelsApart(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	b := NewScopedCore(shared, TagScopePrefix("panel-b"))

	if err := a.ApplyInboundWithUsers(&InboundConfig{Tag: "n1", Port: 1001}, nil, []User{{ID: 1, UUID: "ua"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyInboundWithUsers(&InboundConfig{Tag: "n1", Port: 1002}, nil, []User{{ID: 1, UUID: "ub"}}); err != nil {
		t.Fatal(err)
	}
	if got := shared.tags(); len(got) != 2 {
		t.Fatalf("同名节点应是两个入站，实际 %v", got)
	}
	if shared.inbounds[a.Prefix()+"n1"].Port != 1001 || shared.inbounds[b.Prefix()+"n1"].Port != 1002 {
		t.Fatal("b 的同名节点覆盖了 a 的入站")
	}

	shared.traffic[a.Prefix()+"n1"] = []UserTraffic{{ID: 1, Upload: 10, Download: 20}}
	shared.traffic[b.Prefix()+"n1"] = []UserTraffic{{ID: 1, Upload: 300, Download: 400}}
	gotA, _ := a.GetTraffic("n1")
	if len(gotA) != 1 || gotA[0].Upload != 10 || gotA[0].Download != 20 {
		t.Fatalf("a 取到了不属于它的流量：%+v", gotA)
	}
	gotB, _ := b.GetTraffic("n1")
	if len(gotB) != 1 || gotB[0].Upload != 300 || gotB[0].Download != 400 {
		t.Fatalf("b 的流量被 a 取走了：%+v", gotB)
	}
	if again, _ := a.GetTraffic("n1"); len(again) != 0 {
		t.Fatalf("取出必须清零，却又取到 %+v", again)
	}

	shared.online[b.Prefix()+"n1"] = map[int64][]string{1: {"203.0.113.9"}}
	if got := a.OnlineIPs("n1"); len(got) != 0 {
		t.Fatalf("a 看到了 b 的在线地址：%v", got)
	}
	if got := b.OnlineIPs("n1"); len(got[1]) != 1 {
		t.Fatalf("b 看不到自己的在线地址：%v", got)
	}

	if err := a.DelUsers("n1", []string{"ub"}); err != nil {
		t.Fatal(err)
	}
	if len(shared.users[b.Prefix()+"n1"]) != 1 {
		t.Fatal("a 按名单删用户时动到了 b 的用户")
	}

	if err := a.DelInbound("n1"); err != nil {
		t.Fatal(err)
	}
	if err := b.InboundReady("n1"); err != nil {
		t.Fatalf("a 删入站把 b 的入站删了：%v", err)
	}
	if err := a.InboundReady("n1"); err == nil {
		t.Fatal("a 的入站删除后仍显示就绪")
	}
}

func TestScopedCoreDoesNotMutateCallerConfig(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	cfg := &InboundConfig{Tag: "n1", Port: 1001}
	if err := a.ApplyInbound(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if cfg.Tag != "n1" {
		t.Fatalf("调用方的配置被改了：tag=%q", cfg.Tag)
	}
}

func TestScopedCoreSetInboundOwnerIsScoped(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	a.SetInboundOwner("n1", "scope-a", "n1")
	if got := shared.owners[a.Prefix()+"n1"]; got != [2]string{"scope-a", "n1"} {
		t.Fatalf("归属登记没带前缀：%v", shared.owners)
	}
}

// 心跳查证书到期按面板自己的节点 id 问，内核里的入站带面板前缀：查询要换成带前缀的 tag。
func TestScopedCoreInboundCertNotAfterIsScoped(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	a.InboundCertNotAfter("n1")
	if len(shared.certTags) != 1 || shared.certTags[0] != a.Prefix()+"n1" {
		t.Fatalf("证书到期查询没带前缀：%v", shared.certTags)
	}
}

// 心跳问出站组健康同样按面板自己的节点 id 问，查询要换成带前缀的 tag，不能问到别的面板的入站。
func TestScopedCoreGroupHealthIsScoped(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	a.GroupHealth("n1")
	if len(shared.groupTags) != 1 || shared.groupTags[0] != a.Prefix()+"n1" {
		t.Fatalf("出站组健康查询没带前缀：%v", shared.groupTags)
	}
}

// 视图的 Start、Close 不动共享内核：一个面板的 Server 收尾不能把别人的入站一起关掉。
func TestScopedCoreLifecycleLeavesSharedCoreAlone(t *testing.T) {
	shared := newRecordingCore()
	a := NewScopedCore(shared, TagScopePrefix("panel-a"))
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if shared.started || shared.closed {
		t.Fatalf("视图动了共享内核的生命周期：started=%v closed=%v", shared.started, shared.closed)
	}
	if a.Type() != "recording" {
		t.Fatalf("Type 没透传：%q", a.Type())
	}
}

// 关停时共享内核交出的是全部面板的流量：Filter 只取本面板的，tag 还原；别人的一条都不带出去。
func TestScopedCoreFilterSplitsDrainedTraffic(t *testing.T) {
	a := NewScopedCore(newRecordingCore(), TagScopePrefix("panel-a"))
	b := NewScopedCore(newRecordingCore(), TagScopePrefix("panel-b"))
	all := map[string][]UserTraffic{
		a.Prefix() + "n1": {{ID: 1, Upload: 1, Download: 2}},
		a.Prefix() + "n2": {{ID: 2, Upload: 3, Download: 4}},
		b.Prefix() + "n1": {{ID: 1, Upload: 500, Download: 600}},
		"raw-tag":         {{ID: 9, Upload: 7, Download: 7}},
	}
	gotA := a.Filter(all)
	if len(gotA) != 2 || gotA["n1"][0].Upload != 1 || gotA["n2"][0].Download != 4 {
		t.Fatalf("a 拆出的流量不对：%+v", gotA)
	}
	gotB := b.Filter(all)
	if len(gotB) != 1 || gotB["n1"][0].Upload != 500 {
		t.Fatalf("b 拆出的流量不对：%+v", gotB)
	}
	for tag := range gotA {
		if strings.Contains(tag, "/") {
			t.Fatalf("tag %q 没还原", tag)
		}
	}
	if len(a.Filter(nil)) != 0 {
		t.Fatal("空表应拆出空表")
	}
}

// 多面板：留证目录名取自 tag 前缀，两个面板的游标互不相干。
func TestScopedCoreAccessUsesPanelPrefix(t *testing.T) {
	src := &accessSpy{}
	a := NewScopedCore(src, TagScopePrefix("srv-a"))
	b := NewScopedCore(src, TagScopePrefix("srv-b"))
	_, _ = a.PendingAccess(10)
	_ = b.AckAccess(access.Cursor{Through: 5})
	if want := TagScopePrefix("srv-a"); src.pending != want[:len(want)-1] {
		t.Fatalf("pending panel = %q", src.pending)
	}
	if want := TagScopePrefix("srv-b"); src.acked != want[:len(want)-1] {
		t.Fatalf("acked panel = %q", src.acked)
	}
}

type accessSpy struct {
	Core
	pending, acked string
}

func (s *accessSpy) AccessPending(panel string, _ int) (access.Pending, error) {
	s.pending = panel
	return access.Pending{}, nil
}
func (s *accessSpy) AccessAck(panel string, _ access.Cursor) error { s.acked = panel; return nil }
func (s *accessSpy) AccessStats() access.Stats                     { return access.Stats{} }
