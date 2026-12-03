package node

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/panel"
)

// 多面板共用一个内核的端到端用例：真 NativeCore、真入站、真客户端，两个面板各一个 node.Server。
//
// 故意把最容易串账的条件摆齐：两个面板里节点 id 相同（shared-node）、用户号相同（1）、凭据不同，
// 各自走不同数量的字节。账目必须一个字节不差地落在各自的面板上。

const (
	panelAID = "0190a000-0000-7000-8000-0000000000a1"
	panelBID = "0190a000-0000-7000-8000-0000000000b1"

	userA = "6f1e0c1a-2b3d-4c5e-8f70-00000000000a"
	userB = "6f1e0c1a-2b3d-4c5e-8f70-00000000000b"
)

// scopedServer 是接在共享内核上的一个面板：Server 用加了 tag 前缀的视图，会话是假的。
type scopedServer struct {
	*testServer
	view *core.ScopedCore
}

func newScopedServer(t *testing.T, serverID string, shared core.Core) *scopedServer {
	t.Helper()
	view := core.NewScopedCore(shared, core.TagScopePrefix(serverID))
	clock := newTestClock()
	s := New(Options{
		ServerID: serverID, Kernel: view, Logger: testLogger(),
		Now: clock.now, HostMetrics: testMetrics,
	})
	link := newFakeLink()
	s.link = link
	ts := &scopedServer{testServer: &testServer{Server: s, link: link, clock: clock}, view: view}
	ts.welcome()
	return ts
}

// payloadThrough 经隧道发 n 字节、读回 n 字节（对端是回声服务）。
func payloadThrough(t *testing.T, conn net.Conn, n int) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i)
	}
	if _, err := conn.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, n)); err != nil {
		t.Fatal(err)
	}
}

// reportedTotals 汇总一个会话收到的全部流量报告：按 (节点, 用户号) 累加。同一个 report_id 只算一次，
// 与面板按 report_id 去重的口径一致（没确认的报告每个节拍都会原样重发）。
func reportedTotals(link *fakeLink) map[string][2]uint64 {
	out := map[string][2]uint64{}
	seen := map[string]bool{}
	for _, r := range link.trafficReports() {
		if seen[r.GetReportId()] {
			continue
		}
		seen[r.GetReportId()] = true
		for _, e := range r.GetEntries() {
			key := e.GetNodeId() + "/" + itoa(e.GetUid())
			cur := out[key]
			cur[0] += e.GetUpload()
			cur[1] += e.GetDownload()
			out[key] = cur
		}
	}
	return out
}

// reportAndAck 跑一个上报节拍，并像真面板那样确认收到的每一份报告，直到没有新的报告发出。
func (ts *scopedServer) reportAndAck() {
	ts.report()
	for range 8 {
		reports := ts.link.trafficReports()
		if len(reports) == 0 {
			return
		}
		ts.handleEvent(panel.Event{Kind: panel.EventTrafficAck, ReportID: reports[len(reports)-1].GetReportId()})
		if len(ts.link.trafficReports()) == len(reports) {
			return
		}
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for ; v > 0; v /= 10 {
		b = append([]byte{byte('0' + v%10)}, b...)
	}
	return string(b)
}

func allowLoopbackTargets(t *testing.T) {
	t.Helper()
	outbound.SetBlockPrivateDestinations(false)
	t.Cleanup(func() { outbound.SetBlockPrivateDestinations(true) })
}

func onlineOf(link *fakeLink) []*nodev1.OnlineEntry {
	link.mu.Lock()
	defer link.mu.Unlock()
	var out []*nodev1.OnlineEntry
	for _, m := range link.online {
		out = append(out, m.GetEntries()...)
	}
	return out
}

func TestTwoPanelsOneKernelKeepAccountsExact(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	shared := newNativeKernel(t)
	a := newScopedServer(t, panelAID, shared)
	b := newScopedServer(t, panelBID, shared)

	portA, portB := freeTCPPort(t), freeTCPPort(t)
	// 两个面板各有一个叫 shared-node 的节点、一个用户号为 1 的用户，凭据不同。
	a.config(portConfig(t, "shared-node", "socks", portA))
	a.usersFull("shared-node", "v1", userA)
	b.config(portConfig(t, "shared-node", "socks", portB))
	b.usersFull("shared-node", "v1", userB)
	if !a.node(t, "shared-node").started || !b.node(t, "shared-node").started {
		t.Fatal("同名节点没有各自装上：后来的把先来的入站替换了")
	}

	// 凭据按面板隔离：A 的用户连不上 B 的入站，反之亦然。
	if conn, err := dialSOCKSTunnel(t, portB, userA, echo); err == nil {
		_ = conn.Close()
		t.Fatal("面板 A 的凭据在面板 B 的入站上通过了")
	}
	if conn, err := dialSOCKSTunnel(t, portA, userB, echo); err == nil {
		_ = conn.Close()
		t.Fatal("面板 B 的凭据在面板 A 的入站上通过了")
	}

	// 在线地址：只有 A 的用户连着时，B 的会话里不能出现任何在线条目。
	tunA := mustTunnel(t, dialSOCKSTunnel, portA, userA, echo)
	a.reportAndAck()
	b.reportAndAck()
	if got := onlineOf(a.link); len(got) != 1 || got[0].GetNodeId() != "shared-node" || got[0].GetUid() != 1 {
		t.Fatalf("面板 A 的在线条目 = %v，期望 shared-node/1 一条", got)
	}
	if got := onlineOf(b.link); len(got) != 0 {
		t.Fatalf("面板 B 没有用户在线，却报了在线条目：%v", got)
	}
	tunB := mustTunnel(t, dialSOCKSTunnel, portB, userB, echo)

	// 各走不同数量的字节：A 经 mustTunnel 的 5 字节加 1000 字节，B 的是 5 加 2500。
	payloadThrough(t, tunA, 1000)
	payloadThrough(t, tunB, 2500)
	_ = tunA.Close()
	_ = tunB.Close()
	// 关连接后流量入账是异步的：等两边的计数都到位再取。
	waitForTraffic(t, a, "shared-node", 1005)
	waitForTraffic(t, b, "shared-node", 2505)

	a.reportAndAck()
	b.reportAndAck()
	gotA, gotB := reportedTotals(a.link), reportedTotals(b.link)
	if len(gotA) != 1 || gotA["shared-node/1"] != [2]uint64{1005, 1005} {
		t.Fatalf("面板 A 的账 = %v，期望只有 shared-node/1 且上下行各 1005 字节", gotA)
	}
	if len(gotB) != 1 || gotB["shared-node/1"] != [2]uint64{2505, 2505} {
		t.Fatalf("面板 B 的账 = %v，期望只有 shared-node/1 且上下行各 2505 字节", gotB)
	}

	// 取出即清零：再报几轮不能重复计费，也不能多出别的条目。
	a.reportAndAck()
	b.reportAndAck()
	if again := reportedTotals(a.link); len(again) != 1 || again["shared-node/1"] != [2]uint64{1005, 1005} {
		t.Fatalf("面板 A 的流量被重复上报：%v", again)
	}
	if again := reportedTotals(b.link); len(again) != 1 || again["shared-node/1"] != [2]uint64{2505, 2505} {
		t.Fatalf("面板 B 的流量被重复上报：%v", again)
	}
}

// knownUpload 是某面板此刻知道的、某节点用户 1 的上行字节：已经送出并确认的，加上还在待报缓冲里的。
// 调用方每次都用 reportAndAck 确认，所以没有在途未确认的报告，两部分不会重复计。
func (ts *scopedServer) knownUpload(nodeID string) uint64 {
	total := reportedTotals(ts.link)[nodeID+"/1"][0]
	for k, e := range ts.traffic.pending {
		if k.node == nodeID {
			total += e.Upload
		}
	}
	return total
}

// waitForTraffic 等某面板的节点累计到至少 want 字节的上行：连接关闭后内核入账是异步的，
// 每轮把内核里已入账的取进待报缓冲再看总数。
func waitForTraffic(t *testing.T, ts *scopedServer, nodeID string, want uint64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var seen uint64
	for time.Now().Before(deadline) {
		ts.collectNodeTraffic(ts.node(t, nodeID))
		if seen = ts.knownUpload(nodeID); seen >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等了 5 秒，节点 %s 的上行只累计到 %d 字节，期望 %d", nodeID, seen, want)
}

// 端口先到先得对所有面板一视同仁，冲突原因不泄露别的面板的节点 id。
func TestPortConflictAcrossPanelsDoesNotLeakNodeID(t *testing.T) {
	shared := newNativeKernel(t)
	a := newScopedServer(t, panelAID, shared)
	b := newScopedServer(t, panelBID, shared)
	port := freeTCPPort(t)

	a.config(portConfig(t, "secret-a-node", "socks", port))
	b.config(portConfig(t, "b-wants-same-port", "socks", port))

	if !a.node(t, "secret-a-node").started {
		t.Fatal("先到的面板 A 没占到端口")
	}
	nb := b.node(t, "b-wants-same-port")
	if nb.started {
		t.Fatal("端口已被面板 A 占用，面板 B 的节点却装上了")
	}
	if nb.lastApplyErr == nil || !strings.Contains(nb.lastApplyErr.Error(), "本机其他服务") {
		t.Fatalf("冲突原因 = %v，期望说端口被「本机其他服务」占用", nb.lastApplyErr)
	}
	if strings.Contains(nb.lastApplyErr.Error(), "secret-a-node") {
		t.Fatalf("冲突原因泄露了别的面板的节点 id：%v", nb.lastApplyErr)
	}
}

// 一个面板被吊销（Tombstone）只停它自己的入站，别的面板照常服务、照常记账。
func TestTombstoneOnePanelLeavesOtherServing(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	shared := newNativeKernel(t)
	a := newScopedServer(t, panelAID, shared)
	b := newScopedServer(t, panelBID, shared)
	portA, portB := freeTCPPort(t), freeTCPPort(t)
	a.config(portConfig(t, "shared-node", "socks", portA))
	a.usersFull("shared-node", "v1", userA)
	b.config(portConfig(t, "shared-node", "socks", portB))
	b.usersFull("shared-node", "v1", userB)
	tunB := mustTunnel(t, dialSOCKSTunnel, portB, userB, echo) // 5 字节

	a.handleEvent(panel.Event{Kind: panel.EventTombstone, Reason: "revoked"})

	if conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(int64(portA))), time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("面板 A 被吊销后，它的端口仍在监听")
	}
	if len(a.nodes) != 0 {
		t.Fatalf("面板 A 的节点没清空：%d 个", len(a.nodes))
	}
	if !tunnelEchoes(tunB) { // 再 5 字节
		t.Fatal("面板 A 被吊销牵连断开了面板 B 的连接")
	}
	if err := shared.InboundReady(b.view.Prefix() + "shared-node"); err != nil {
		t.Fatalf("面板 B 的入站不再就绪：%v", err)
	}
	payloadThrough(t, tunB, 400)
	_ = tunB.Close()
	waitForTraffic(t, b, "shared-node", 410)
	b.reportAndAck()
	if got := reportedTotals(b.link); len(got) != 1 || got["shared-node/1"] != [2]uint64{410, 410} {
		t.Fatalf("面板 B 在 A 被吊销之后的账 = %v，期望只有 shared-node/1 且上下行各 410", got)
	}
}

// 关停：真内核交出的最后一轮流量，按面板前缀拆开后各报各的。
func TestShutdownDrainSplitsRealKernelTrafficByPanel(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	shared := newNativeKernel(t)
	a := newScopedServer(t, panelAID, shared)
	b := newScopedServer(t, panelBID, shared)
	portA, portB := freeTCPPort(t), freeTCPPort(t)
	a.config(portConfig(t, "shared-node", "socks", portA))
	a.usersFull("shared-node", "v1", userA)
	b.config(portConfig(t, "shared-node", "socks", portB))
	b.usersFull("shared-node", "v1", userB)

	tunA := mustTunnel(t, dialSOCKSTunnel, portA, userA, echo)
	tunB := mustTunnel(t, dialSOCKSTunnel, portB, userB, echo)
	payloadThrough(t, tunA, 700)
	payloadThrough(t, tunB, 1900)

	// 连接还开着就关内核：在途连接此时把流量入账，随 CloseAndDrainTraffic 一并交出。
	drained, err := shared.CloseAndDrainTraffic()
	if err != nil {
		t.Logf("关停内核: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	a.Shutdown(ctx, a.view.Filter(drained), true)
	b.Shutdown(ctx, b.view.Filter(drained), true)

	if got := reportedTotals(a.link); len(got) != 1 || got["shared-node/1"] != [2]uint64{705, 705} {
		t.Fatalf("面板 A 的最后一轮流量 = %v，期望只有 shared-node/1 且各 705", got)
	}
	if got := reportedTotals(b.link); len(got) != 1 || got["shared-node/1"] != [2]uint64{1905, 1905} {
		t.Fatalf("面板 B 的最后一轮流量 = %v，期望只有 shared-node/1 且各 1905", got)
	}
}
