package kernel

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"

	"github.com/aegispanel/nodeagent/core"
	M "github.com/sagernet/sing/common/metadata"
)

// DEF-101：每个信号场景都要经真实的监听器 / 适配器触发一次，而不只是在映射表里查一行。
// 做法：打开一个全新的引擎，对真实入站做一次对应的敌意（或异常）动作，等 ScenarioCounts 里对应项增加。

func scenarioWait(t *testing.T, sc Scenario, before [numScenarios]int64, timeout time.Duration) {
	t.Helper()
	scenarioWaitN(t, sc, before, 1, timeout)
}

// scenarioWaitN 等 sc 比 before 至少多 n 条。连发 n 次再等「增加了」不够：服务端在关掉连接
// 之后才记信号（trojan 的 serveConn 先 defer Close，返回后才上报），客户端那一侧收尾时
// 最后几条可能还没记，要等的是条数。计数在分数与上报窗口落下之后才加（signalEx），
// 等到 n 条也就等到了这 n 条的分数。
func scenarioWaitN(t *testing.T, sc Scenario, before [numScenarios]int64, n int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ScenarioCounts()[sc]-before[sc] >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s 没有在 %v 内增加到 %d 条；各场景变化：%v", sc, timeout, n, scenarioDiff(before, ScenarioCounts()))
}

func scenarioDiff(a, b [numScenarios]int64) map[string]int64 {
	out := map[string]int64{}
	for i := range a {
		if b[i] != a[i] {
			out[Scenario(i).String()] = b[i] - a[i]
		}
	}
	return out
}

func startScenarioTrojan(t *testing.T, extra map[string]any) string {
	t.Helper()
	upstream, target := startProxyEcho(t)
	t.Cleanup(func() { _ = upstream.Close() })
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(target.(*net.TCPAddr)).Unwrap()}
	addr, _ := startProbeInbound(t, "trojan", extra, plane)
	return addr
}

// 重放：各协议的真实适配器在重放时返回的错误带有类型标记，漏斗据此映射成 replay_hit。
func TestDefenseReplayScenarioThroughSSAdapter(t *testing.T) {
	adapter := newSSBenchAdapter(t, "chacha20-ietf-poly1305", 20)
	remote := ssTestAddr("192.0.2.78")
	wire := buildSSClientRequest(t, adapter.method, ssBenchPassword(5), []byte("x"))
	conn := &ssBenchConn{}
	conn.reset(wire, remote)
	if _, _, _, err := adapter.readRequest(conn); err != nil {
		t.Fatal(err)
	}
	conn.reset(wire, remote)
	_, _, _, err := adapter.readRequest(conn)
	if err == nil {
		t.Fatal("重放首包被放行")
	}
	if got := scenarioFor(ConnError{Stage: StageSession, Err: err}); got != ScenarioReplayHit {
		t.Fatalf("SS 重放应映射为 replay_hit，实际 %s（%v）", got, err)
	}
	for name, e := range map[string]error{"ss2022 udp": errSS2022UDPReplay, "ss udp": errSSUDPReplay} {
		if got := scenarioFor(ConnError{Stage: StageSession, Err: e}); got != ScenarioReplayHit {
			t.Errorf("%s 重放应映射为 replay_hit，实际 %s", name, got)
		}
	}
}

// 防回归：普通认证失败不能被当成重放。
func TestDefensePlainAuthFailureIsNotReplay(t *testing.T) {
	err := base.MarkConnError(base.ConnErrAuth, fmt.Errorf("replay protection mentioned in text only"))
	if got := scenarioFor(ConnError{Stage: StageSession, Err: err}); got != ScenarioAuthFail {
		t.Fatalf("文本里带 replay 的普通认证失败应是 auth_fail，实际 %s", got)
	}
}

// UDP 适配器：重放包在握手校验前来源可伪造（I10），所以信号只计数、不进来源表，
// 同一个 IP 的 TCP 握手不受影响。
func TestDefenseUDPAdapterSignalsAreObservationOnly(t *testing.T) {
	g, _ := newTestGuard(t)
	user := core.User{ID: 8862, UUID: "ss-udp-observe"}
	a := startSSUDPAdapter(t, &udpRelayTestPlane{}, user)
	u := a.loadUsers().list[0]
	sink, recvCount := startSSReplaySink(t)
	pkt, err := a.encodeUDPPacket(make([]byte, ssUDPEncodeBufSize), u.MasterKey, M.SocksaddrFromNet(sink), []byte("observe-me"))
	if err != nil {
		t.Fatal(err)
	}
	pkt = append([]byte(nil), pkt...)
	raw, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: a.spec.Config.Port})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	before := ScenarioCounts()
	observed := g.udpObserved.Load()
	for i := 0; i < 4; i++ {
		if _, err := raw.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	// 首包认证后只登记会话，上游在会话自己的 goroutine 里建好才把它从建立期小队列发出去；三个重放包在那之前
	// 就在 acceptUDPSalt 同步判掉、各报一条 replay_hit。所以 replay_hit 出现不代表首包已到 sink：
	// 等本适配器判完三个重放、首包也到了 sink 再数（重放包被错放行时判不满三个，照样红）。
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		return a.udpDrops.replay.Load() == 3 && recvCount() >= 1, fmt.Sprintf("replay=%d sink=%d", a.udpDrops.replay.Load(), recvCount())
	}); !ok {
		t.Fatalf("重放没判完或首包没到 sink：%s", why)
	}
	scenarioWait(t, ScenarioReplayHit, before, 3*time.Second)
	if recvCount() != 1 {
		t.Fatalf("重放包只应放行首包，sink 收到 %d", recvCount())
	}
	if g.udpObserved.Load() <= observed {
		t.Fatal("UDP 信号应记入 udpObserved")
	}
	// 首包认证成功，设备登记会把该 IP 记成「认证成功过」；重放不该给它加任何失败分。
	if e := entryOf(g, "127.0.0.1"); e == nil || e.score != 0 || !e.good(g.now()) {
		t.Fatalf("UDP 重放不该产生失败分，条目 %+v", e)
	}
	var slot guardSlot
	if !g.acquireHandshake(tcpAddr("127.0.0.1"), &slot) {
		t.Fatal("同 IP 的 TCP 握手不该因 UDP 重放被限")
	}
	slot.release()
}
