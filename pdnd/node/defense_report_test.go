package node

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// defenseKernel 在假内核上加防御窗口：每次取数按调用顺序给下一个预置窗口。
type defenseKernel struct {
	*fakeKernel
	mu      sync.Mutex
	windows []core.DefenseWindow
	drains  int
}

func (k *defenseKernel) DrainDefenseWindow(consumer string, now time.Time) core.DefenseWindow {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.drains++
	if len(k.windows) == 0 {
		return core.DefenseWindow{Start: now, End: now, Stats: core.DefenseStats{Mode: "enforce"}}
	}
	w := k.windows[0]
	k.windows = k.windows[1:]
	return w
}

// defenseLink 在假会话上加 SendDefenseReport；reject 为真时发送失败（队列满或流已断）。
type defenseLink struct {
	*fakeLink
	rmu     sync.Mutex
	reject  bool
	reports []*nodev1.DefenseReport
}

func (l *defenseLink) SendDefenseReport(m *nodev1.DefenseReport) bool {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	if l.reject {
		return false
	}
	l.reports = append(l.reports, proto.Clone(m).(*nodev1.DefenseReport))
	return true
}

func (l *defenseLink) setReject(v bool) { l.rmu.Lock(); l.reject = v; l.rmu.Unlock() }
func (l *defenseLink) got() []*nodev1.DefenseReport {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	return append([]*nodev1.DefenseReport(nil), l.reports...)
}

func newDefenseServer(t *testing.T) (*testServer, *defenseKernel, *defenseLink) {
	t.Helper()
	k := &defenseKernel{fakeKernel: newFakeKernel()}
	ts := newTestServer(t, k, "")
	dl := &defenseLink{fakeLink: ts.link}
	ts.Server.link = dl
	return ts, k, dl
}

func welcomeWith(ts *testServer, features ...string) {
	ts.handleEvent(panel.Event{Kind: panel.EventWelcome, Welcome: &nodev1.Welcome{SessionId: "s", PushIntervalSec: 60, HeartbeatIntervalSec: 30, Features: features}})
}

func bucket(src string, sc uint8, count uint32, inbound string) core.DefenseBucket {
	return core.DefenseBucket{Source: src, Scenario: sc, Count: count, Inbound: inbound,
		First: time.Unix(1_800_000_000, 0), Last: time.Unix(1_800_000_030, 0), Level: 2}
}

// 面板没声明 defense_v1：不取窗口，也不发。
func TestDefenseReportNotSentWithoutFeature(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	k.windows = []core.DefenseWindow{{Buckets: []core.DefenseBucket{bucket("203.0.113.1", 6, 3, "n1")}}}
	welcomeWith(ts)
	ts.report()
	if k.drains != 0 || len(dl.got()) != 0 {
		t.Fatalf("没协商 defense_v1 不该取窗口或发送：取 %d 次，发 %d 份", k.drains, len(dl.got()))
	}
}

// 协商后：窗口封成一份报告，boot_id 稳定、batch_seq 递增，内容与窗口一致。
func TestDefenseReportSentAfterNegotiation(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	k.windows = []core.DefenseWindow{
		{Start: time.Unix(1_800_000_000, 0), End: time.Unix(1_800_000_060, 0), Dropped: 2,
			Buckets: []core.DefenseBucket{bucket("203.0.113.1", 6, 30, "n1"), bucket("2001:db8:1:2::", 2, 4, "")},
			Stats:   core.DefenseStats{Mode: "monitor", TrackedSources: 2, Tarpitted: 9}},
		{Buckets: []core.DefenseBucket{bucket("203.0.113.2", 7, 1, "n2")}},
	}
	ts.report()
	ts.clock.advance(time.Minute)
	ts.report()
	got := dl.got()
	if len(got) != 2 {
		t.Fatalf("应发 2 份，实际 %d", len(got))
	}
	if got[0].BootId == "" || got[0].BootId != got[1].BootId {
		t.Fatalf("boot_id 应非空且稳定：%q %q", got[0].BootId, got[1].BootId)
	}
	if got[0].BatchSeq != 1 || got[1].BatchSeq != 2 {
		t.Fatalf("batch_seq 应递增：%d %d", got[0].BatchSeq, got[1].BatchSeq)
	}
	r := got[0]
	if r.DroppedBuckets != 2 || len(r.Buckets) != 2 || r.Stats.GetMode() != "monitor" || r.Stats.GetTarpitted() != 9 {
		t.Fatalf("第一份内容不对：%+v", r)
	}
	b := r.Buckets[0]
	if b.Source != "203.0.113.1" || b.Scenario != nodev1.DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL || b.Count != 30 ||
		b.Inbound != "n1" || b.Level != 2 || b.FirstUnixMs != 1_800_000_000_000 || b.LastUnixMs != 1_800_000_030_000 {
		t.Fatalf("桶映射不对：%+v", b)
	}
}

// 端口摘要三个数原样进报告，互不串位；没有采样的桶保持全 0（面板据此知道没有信息）。
func TestDefenseReportCarriesPortSummary(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	withPorts := bucket("203.0.113.1", 6, 30, "n1")
	withPorts.PortPairs, withPorts.PortSame, withPorts.PortSeq = 29, 17, 5
	k.windows = []core.DefenseWindow{{Buckets: []core.DefenseBucket{withPorts, bucket("203.0.113.2", 6, 3, "n1")}}}
	ts.report()
	got := dl.got()
	if len(got) != 1 || len(got[0].Buckets) != 2 {
		t.Fatalf("应发 1 份 2 桶：%+v", got)
	}
	if b := got[0].Buckets[0]; b.PortPairs != 29 || b.PortSame != 17 || b.PortSeq != 5 {
		t.Fatalf("端口摘要映射不对：%+v", b)
	}
	if b := got[0].Buckets[1]; b.PortPairs != 0 || b.PortSame != 0 || b.PortSeq != 0 {
		t.Fatalf("没采样的桶应全 0：%+v", b)
	}
}

// 空窗口不刷屏：什么都没发生时，间隔不到 5 分钟不发；到了发一份只带统计的。
func TestDefenseIdleWindowsAreThrottled(t *testing.T) {
	ts, _, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	for i := 0; i < 4; i++ {
		ts.clock.advance(time.Minute)
		ts.report()
	}
	if n := len(dl.got()); n != 0 {
		t.Fatalf("4 分钟内空窗口不该发，实际 %d 份", n)
	}
	ts.clock.advance(2 * time.Minute)
	ts.report()
	got := dl.got()
	if len(got) != 1 || len(got[0].Buckets) != 0 || got[0].Stats.GetMode() != "enforce" {
		t.Fatalf("5 分钟后应发一份只带统计的报告：%+v", got)
	}
}

// 面板不可达：报告留在有界队列里，恢复后按序补发；队列满了丢最旧的并把桶数计入 dropped_buckets。
func TestDefensePendingQueueIsBoundedAndDropsOldest(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	dl.setReject(true)
	total := defensePendingMax + 3
	for i := 0; i < total; i++ {
		k.windows = append(k.windows, core.DefenseWindow{Buckets: []core.DefenseBucket{
			bucket(fmt.Sprintf("203.0.113.%d", i+1), 6, 1, "n1"), bucket(fmt.Sprintf("198.51.100.%d", i+1), 6, 1, "n1")}})
	}
	for i := 0; i < total; i++ {
		ts.clock.advance(time.Minute)
		ts.report()
	}
	if n := len(ts.defense.pending); n != defensePendingMax {
		t.Fatalf("待发队列应封顶 %d，实际 %d", defensePendingMax, n)
	}
	if ts.defense.droppedReports != 3 {
		t.Fatalf("应挤掉 3 份最旧的，实际 %d", ts.defense.droppedReports)
	}
	if ts.defense.pending[0].BatchSeq != 4 {
		t.Fatalf("队首应是第 4 份（最旧的 3 份被挤掉），实际 %d", ts.defense.pending[0].BatchSeq)
	}
	dl.setReject(false)
	k.windows = []core.DefenseWindow{{Buckets: []core.DefenseBucket{bucket("203.0.113.99", 6, 1, "n1")}}}
	ts.clock.advance(time.Minute)
	ts.report()
	got := dl.got()
	if len(got) != defensePendingMax {
		t.Fatalf("恢复后队列（含新窗口，仍封顶 %d）应全部补发，实际 %d", defensePendingMax, len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].BatchSeq != got[i-1].BatchSeq+1 {
			t.Fatalf("补发应按序：%d 之后是 %d", got[i-1].BatchSeq, got[i].BatchSeq)
		}
	}
	if len(ts.defense.pending) != 0 {
		t.Fatalf("补发后队列应空，实际 %d", len(ts.defense.pending))
	}
	// 记账守恒：送达的桶 + 送达报告里声明的丢弃 + 还没落进任何报告的丢弃 = 产生过的桶（11 个窗口各 2 个，加恢复后的 1 个）。
	var delivered, declared uint64
	for _, r := range got {
		delivered += uint64(len(r.Buckets))
		declared += r.DroppedBuckets
	}
	if want := uint64(total*2 + 1); delivered+declared+ts.defense.carriedDrops != want {
		t.Fatalf("桶记账不守恒：送达 %d + 声明丢弃 %d + 待带出 %d != 产生 %d", delivered, declared, ts.defense.carriedDrops, want)
	}
	if declared == 0 {
		t.Fatal("被挤掉的桶数应在后续报告里声明")
	}
}

// 一份报告的桶数有上限，多出的计入 dropped_buckets。
func TestDefenseReportBucketCap(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	var bs []core.DefenseBucket
	for i := 0; i < defenseMaxBucketsPerReport+37; i++ {
		bs = append(bs, bucket(fmt.Sprintf("10.%d.%d.1", i>>8, i&255), 6, 1, "n1"))
	}
	k.windows = []core.DefenseWindow{{Buckets: bs}}
	ts.report()
	got := dl.got()
	if len(got) != 1 {
		t.Fatalf("应发 1 份，实际 %d", len(got))
	}
	if len(got[0].Buckets) != defenseMaxBucketsPerReport || got[0].DroppedBuckets != 37 {
		t.Fatalf("应封顶 %d 个桶并记 37 个丢弃：%d 桶，丢弃 %d", defenseMaxBucketsPerReport, len(got[0].Buckets), got[0].DroppedBuckets)
	}
}

// 断流后协商状态清掉，新流没声明就不再发；重连后重新声明就继续。
func TestDefenseNegotiationResetsOnDisconnect(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	ts.disconnect()
	k.windows = []core.DefenseWindow{{Buckets: []core.DefenseBucket{bucket("203.0.113.1", 6, 3, "n1")}}}
	ts.report()
	if len(dl.got()) != 0 || k.drains != 0 {
		t.Fatal("断流后不该取窗口或发送")
	}
	welcomeWith(ts, panel.FeatureDefense)
	ts.report()
	if len(dl.got()) != 1 {
		t.Fatalf("重连并协商后应发出，实际 %d 份", len(dl.got()))
	}
}

// 内核不是防御层（没实现 DefenseReporter）：协商了也什么都不做。
func TestDefenseReportNeedsDefenseKernel(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	dl := &defenseLink{fakeLink: ts.link}
	ts.Server.link = dl
	welcomeWith(ts, panel.FeatureDefense)
	ts.report()
	if len(dl.got()) != 0 {
		t.Fatal("没有防御层的内核不该发报告")
	}
}

// 旧链接（不实现 SendDefenseReport）：不崩，报告留在队列里。
func TestDefenseReportWithLegacyLink(t *testing.T) {
	k := &defenseKernel{fakeKernel: newFakeKernel(), windows: []core.DefenseWindow{{Buckets: []core.DefenseBucket{bucket("203.0.113.1", 6, 3, "n1")}}}}
	ts := newTestServer(t, k, "")
	welcomeWith(ts, panel.FeatureDefense)
	ts.report()
	if n := len(ts.defense.pending); n != 1 {
		t.Fatalf("旧链接下报告应留在队列，实际 %d", n)
	}
}

// 线上字节里不含用户标识：哪怕节点上有用户名单，编码出的报告也只有来源/场景/计数/时间/标签。
func TestDefenseReportWireHasNoSecrets(t *testing.T) {
	ts, k, dl := newDefenseServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	const secretUUID = "11111111-2222-4333-8444-555555555555"
	ts.usersFull("node-1", "v1", secretUUID)
	k.windows = []core.DefenseWindow{{Buckets: []core.DefenseBucket{bucket("203.0.113.1", 6, 3, "node-1")}}}
	ts.report()
	got := dl.got()
	if len(got) != 1 {
		t.Fatalf("应发 1 份，实际 %d", len(got))
	}
	wire, err := proto.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), secretUUID) {
		t.Fatal("报告字节里出现了用户 UUID")
	}
}

// defenseKernel 的 DefenseController 实现：记下收到的设置，按 failApply 决定是否拒绝。
type settingsKernel struct {
	*defenseKernel
	applied  []core.PanelDefenseSettings
	consumer []string
	failWith error
}

func (k *settingsKernel) ApplyPanelDefense(consumer string, s core.PanelDefenseSettings) error {
	if k.failWith != nil {
		return k.failWith
	}
	k.consumer = append(k.consumer, consumer)
	k.applied = append(k.applied, s)
	return nil
}

func newSettingsServer(t *testing.T) (*testServer, *settingsKernel) {
	t.Helper()
	k := &settingsKernel{defenseKernel: &defenseKernel{fakeKernel: newFakeKernel()}}
	return newTestServer(t, k, ""), k
}

func settingsEvent(rev uint64) panel.Event {
	return panel.Event{Kind: panel.EventDefenseSettings, DefenseSettings: &nodev1.DefenseSettings{
		Revision: rev, Mode: "enforce", Level2: "enforce", Level3: "monitor", Level4: "monitor", Level5: "off",
	}}
}

// 协商了 defense_v1 的流上收到的开关交给内核，取数方名用本服务器 id（与取窗口一致）。
func TestDefenseSettingsAppliedToKernel(t *testing.T) {
	ts, k := newSettingsServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	ts.handleEvent(settingsEvent(7))
	if len(k.applied) != 1 {
		t.Fatalf("应应用 1 次，得 %d", len(k.applied))
	}
	got := k.applied[0]
	if got.Revision != 7 || got.Mode != "enforce" || got.Level3 != "monitor" || got.Level5 != "off" {
		t.Fatalf("设置内容不对：%+v", got)
	}
	if k.consumer[0] != testServerID {
		t.Fatalf("取数方名应是服务器 id，得 %q", k.consumer[0])
	}
}

// 没协商 defense_v1 的流上收到的开关一律忽略；内核拒绝时只记日志，不崩。
func TestDefenseSettingsIgnoredWithoutNegotiationOrWhenRejected(t *testing.T) {
	ts, k := newSettingsServer(t)
	welcomeWith(ts) // 没带 defense_v1
	ts.handleEvent(settingsEvent(1))
	if len(k.applied) != 0 {
		t.Fatal("没协商就不该应用")
	}
	welcomeWith(ts, panel.FeatureDefense)
	k.failWith = errors.New("bad")
	ts.handleEvent(settingsEvent(2))
	ts.handleEvent(panel.Event{Kind: panel.EventDefenseSettings}) // nil 设置
	if len(k.applied) != 0 {
		t.Fatal("被内核拒绝的设置不该记为已应用")
	}
}

// 内核不是防御层（没实现 DefenseController）：收到设置也不崩。
func TestDefenseSettingsWithoutControllerKernel(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	welcomeWith(ts, panel.FeatureDefense)
	ts.handleEvent(settingsEvent(1))
}
