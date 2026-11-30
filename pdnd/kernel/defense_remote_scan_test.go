package kernel

// DEF-801 的真实远端补充：前面那套对抗用例注入的是「生产同一条入口」，证明的是信号 → 评分 → 处置这条链。
// 这里补的是另一端：**真的用 masscan / nmap / 裸 TCP 从另一个网络命名空间打过来**，看真实入站上到底发生什么。
//
// 只在 Linux root + 有 masscan / nmap 时跑，否则跳过。隔离方式：只有**客户端**在独立的 network namespace 里，
// 与服务端（本进程，宿主命名空间）用 veth 相连；测试进程本身不 unshare，所以不会重蹈
// `TestListeningTCPPortsRealProc` 那个「线程带着命名空间回到池里」的覆辙。
//
// 断言的仍然是两件事：扫描方的行为被记成哪一类信号、以及**同一时刻真实客户端能不能照常用**。
// 后者是这类测试真正的价值——真实扫描流量最容易造成的伤害是「顺手把正常连接也限了」。

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

// remoteScanEnv 是一次真实远端扫描需要的隔离环境：客户端命名空间 + 连到宿主的 veth。
type remoteScanEnv struct {
	ns       string // 扫描方的网络命名空间名
	clientIP string // 扫描方在 veth 上的地址
	serverIP string // 宿主侧 veth 地址（入站监听的就是它）
	port     int
}

func (e remoteScanEnv) addr() string { return net.JoinHostPort(e.serverIP, strconv.Itoa(e.port)) }

// exec 在扫描方的命名空间里跑命令；扫描工具返回非零是常态，输出一律记下来给断言用。
func (e remoteScanEnv) exec(t *testing.T, name string, args ...string) string {
	t.Helper()
	full := append([]string{"netns", "exec", e.ns, name}, args...)
	out, err := exec.Command("ip", full...).CombinedOutput()
	if err != nil {
		t.Logf("%s 退出非零（扫描工具打不通时这是常态）：%v\n%s", name, err, out)
	}
	return string(out)
}

// setupRemoteScan 建一个只有客户端的 network namespace，用 veth 连到宿主。
// 搭不起来就跳过：这条用例的价值在能跑的环境里，跑不了的环境不该让整套测试变红。
func setupRemoteScan(t *testing.T, port int) remoteScanEnv {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("需要 root 建 network namespace")
	}
	for _, bin := range []string{"ip", "masscan", "nmap"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("缺 %s", bin)
		}
	}
	ns := "pdscan-cli-" + strconv.Itoa(os.Getpid())
	const (
		serverIP = "10.211.0.1" // 宿主侧 veth
		clientIP = "10.211.0.2" // 扫描方
	)
	del := func() { _ = exec.Command("ip", "netns", "del", ns).Run() }
	del()
	t.Cleanup(del)
	delLink := func() { _ = exec.Command("ip", "link", "del", "pdscan-host").Run() }
	delLink()
	t.Cleanup(delLink)

	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Skipf("搭不起隔离网络（%s %v）：%v\n%s", name, args, err, out)
		}
	}
	run("ip", "netns", "add", ns)
	run("ip", "link", "add", "pdscan-host", "type", "veth", "peer", "name", "pdscan-cli")
	run("ip", "link", "set", "pdscan-cli", "netns", ns)
	run("ip", "addr", "add", serverIP+"/24", "dev", "pdscan-host")
	run("ip", "link", "set", "pdscan-host", "up")
	run("ip", "netns", "exec", ns, "ip", "addr", "add", clientIP+"/24", "dev", "pdscan-cli")
	run("ip", "netns", "exec", ns, "ip", "link", "set", "pdscan-cli", "up")
	run("ip", "netns", "exec", ns, "ip", "link", "set", "lo", "up")
	// masscan 自己不做路由选择，要求有默认路由才肯跑；加一条指向宿主 veth 的默认路由。
	run("ip", "netns", "exec", ns, "ip", "route", "add", "default", "via", serverIP)
	return remoteScanEnv{ns: ns, clientIP: clientIP, serverIP: serverIP, port: port}
}

// startRemoteTrojan 起一个监听所有地址（含 veth）的真实 Trojan 入站，返回可反复连的上游。
func startRemoteTrojan(t *testing.T, port int) {
	t.Helper()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(upstream.Addr()).Unwrap()}
	certPath, keyPath := testXHTTPServerCertFiles(t)
	raw := map[string]any{"network": "tcp", "tls": true, "cert_path": certPath, "key_path": keyPath}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "trojan", Listen: "0.0.0.0", Port: port, Raw: raw}}
	adapter, err := NewDefaultAdapterRegistry().New(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	if err := adapter.AddUsers([]core.User{{ID: 932, UUID: "6f1a6a2b-0d3a-4c62-9c8e-3a3c8d9b7e11"}}); err != nil {
		t.Fatal(err)
	}
}

// 真实 masscan 全端口段扫一遍：不发 ClientHello（masscan 连上就走），所以在节点上由内核层
// syn_scan 覆盖，进程内看不到任何 TLS 信号。这条用例钉住「masscan 不该被误判成 TLS 指纹」，
// 并确认扫描期间真实客户端照常连通——这是真实扫描最容易造成的伤害。
func TestRemoteScanMasscanDoesNotHurtRealClient(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, chaosEnforce)
	port := reserveTCPPort(t)
	env := setupRemoteScan(t, port)
	startRemoteTrojan(t, port)

	// 同一时刻：真实客户端在连（宿主侧，等价于正常用户）。
	upstreamOK := make(chan error, 1)
	go func() {
		time.Sleep(1500 * time.Millisecond) // 让 masscan 先跑起来
		conn, err := net.DialTimeout("tcp", env.addr(), 2*time.Second)
		if err != nil {
			upstreamOK <- err
			return
		}
		_ = conn.Close()
		upstreamOK <- nil
	}()

	before := ScenarioCounts()
	out := env.exec(t, "masscan", "-p"+strconv.Itoa(port)+",1-2000", env.serverIP, "--rate", "2000", "--wait", "2")
	t.Logf("masscan 输出：\n%s", out)
	// masscan 没跑起来时它什么也没证明——不能让「工具报错」冒充「扫描被正确处理」。
	if !strings.Contains(out, "Discovered open port") && !strings.Contains(out, "open tcp") {
		t.Fatalf("masscan 没真的扫到端口，这条用例什么都没证明：\n%s", out)
	}

	if err := <-upstreamOK; err != nil {
		t.Fatalf("masscan 扫描期间真实客户端连不上：%v", err)
	}
	// masscan 不发 ClientHello：这条路径不该产生任何 TLS 类信号（只可能由内核层补 syn_scan）。
	fp := ScenarioCounts()[ScenarioScannerFP] - before[ScenarioScannerFP]
	if fp != 0 {
		t.Errorf("masscan 不发 ClientHello，不该命中扫描器指纹，实际 %d", fp)
	}
	// 处理器层面的关键结论：真实客户端来源（宿主侧 10.211.0.1）没有被升级。
	if lvl := levelOfSource(g, env.serverIP); lvl != 0 {
		t.Errorf("扫描方不该让服务端来源升级，实际 L%d", lvl)
	}
}

// 真实 nmap 的 ssl-enum-ciphers：它会发大量 ClientHello，属于 tlsfp 能识别的枚举行为。
// 断言它真的被记成 scanner_fp（而不是靠注入向量），并且真实客户端仍然可用。
func TestRemoteScanNmapEnumIsFlagged(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, chaosEnforce)
	port := reserveTCPPort(t)
	env := setupRemoteScan(t, port)
	startRemoteTrojan(t, port)

	before := ScenarioCounts()
	// --version-light 足够发多轮 ClientHello；-Pn 跳过主机发现（veth 上没有 ICMP 也是通的）。
	out := env.exec(t, "nmap", "-Pn", "-p", strconv.Itoa(port), "--version-light", "-sV", env.serverIP)
	t.Logf("nmap 输出：\n%s", out)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ScenarioCounts()[ScenarioScannerFP] > before[ScenarioScannerFP] {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := ScenarioCounts()[ScenarioScannerFP] - before[ScenarioScannerFP]; got == 0 {
		t.Fatalf("nmap 的 ClientHello 应被记成 scanner_fp，实际 0（各场景变化 %v）", scenarioDiff(before, ScenarioCounts()))
	}
	// 扫描方来源升级不代表服务端自己升级。
	if lvl := levelOfSource(g, env.serverIP); lvl != 0 {
		t.Errorf("真正被记的是扫描方来源，服务端来源不该升级，实际 L%d", lvl)
	}
}
