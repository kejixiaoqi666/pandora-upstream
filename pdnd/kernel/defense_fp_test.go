package kernel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/internal/tlsfp"
	utls "github.com/refraction-networking/utls"
)

// nmap 的真实 ClientHello 向量（由 internal/tlsfp 的测试钉住分类结果；这里只验证接线）。
func nmapHelloVectors(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "internal", "tlsfp", "testdata", "nmap-enum.hex"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var out [][]byte
	for sc.Scan() {
		b, err := hex.DecodeString(sc.Text())
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	if len(out) < 10 {
		t.Fatalf("向量太少：%d", len(out))
	}
	return out
}

func sendFPHello(t *testing.T, addr string, b []byte) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write(b)
	_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 64)
	_, _ = c.Read(buf)
	_ = c.Close()
}

func scannerFPCount() int64 { return ScenarioCounts()[ScenarioScannerFP] }

func settle() { time.Sleep(300 * time.Millisecond) }

// 真实 TLS 入站（trojan）：nmap 的每个探测都发出一条 scanner_fp。
func TestScannerFPFromNmapOnTLSInbound(t *testing.T) {
	newTestGuard(t)
	addr := startScenarioTrojan(t, nil)
	skipped := 0
	for i, v := range nmapHelloVectors(t) {
		// 标准库在调用 GetConfigForClient 之前就拒掉了 SSLv3 的 ClientHello，这类探测在 TLS 入站上只留下 tls_garbage
		// （REALITY 入站用自己的解析，看得到，见下一个测试）。
		if h, err := tlsfp.ParseHandshake(v[5:]); err == nil && h.LegacyVersion == 0x0300 {
			skipped++
			continue
		}
		before := scannerFPCount()
		sendFPHello(t, addr, v)
		deadline := time.Now().Add(3 * time.Second)
		for scannerFPCount() == before && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if scannerFPCount() == before {
			t.Fatalf("向量 %d 没有触发 scanner_fp", i)
		}
	}
	if skipped != 7 { // 29 个向量里有 7 个 SSLv3
		t.Fatalf("跳过的 SSLv3 向量数异常：%d", skipped)
	}
}

// 真实客户端预设完成握手，且一条 scanner_fp 都不发；观测挂在 GetConfigForClient 上，不能影响握手本身。
func TestScannerFPSilentForRealClientsOnTLSInbound(t *testing.T) {
	newTestGuard(t)
	addr := startScenarioTrojan(t, nil)
	presets := map[string]utls.ClientHelloID{
		"chrome": utls.HelloChrome_Auto, "firefox": utls.HelloFirefox_Auto, "safari": utls.HelloSafari_Auto,
		"ios": utls.HelloIOS_Auto, "edge": utls.HelloEdge_Auto,
	}
	before, inspected := scannerFPCount(), fpInspected.Load()
	for name, id := range presets {
		for _, sni := range []string{"www.example.com", ""} {
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			u := utls.UClient(c, &utls.Config{ServerName: sni, InsecureSkipVerify: true}, id)
			_ = u.SetDeadline(time.Now().Add(5 * time.Second))
			if err := u.Handshake(); err != nil {
				t.Fatalf("%s sni=%q 握手失败：%v", name, sni, err)
			}
			_ = u.Close()
		}
	}
	cfgs := []*tls.Config{
		{InsecureSkipVerify: true, ServerName: "www.example.com"},
		{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}},
		{InsecureSkipVerify: true},
	}
	for i, cfg := range cfgs {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		tc := tls.Client(c, cfg)
		_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
		if err := tc.Handshake(); err != nil {
			t.Fatalf("Go 客户端 %d 握手失败：%v", i, err)
		}
		_ = tc.Close()
	}
	settle()
	if got := scannerFPCount() - before; got != 0 {
		t.Fatalf("真实客户端触发了 %d 条 scanner_fp", got)
	}
	if got := fpInspected.Load() - inspected; got < 13 { // 5 个预设 × 2 + 3 个 Go 客户端
		t.Fatalf("观测只看到 %d 个 ClientHello，观测没有挂上", got)
	}
}

// 总开关关了就一条都不发（也不解析）。
func TestScannerFPOffWhenDefenseOff(t *testing.T) {
	newTestGuard(t, func(c *DefenseConfig) { c.Master = DefenseOff })
	addr := startScenarioTrojan(t, nil)
	before, inspected := scannerFPCount(), fpInspected.Load()
	ln := realityFPSetup(t)
	for _, v := range nmapHelloVectors(t)[:5] {
		sendFPHello(t, addr, v)
		sendFPHello(t, ln.Addr().String(), v)
	}
	settle()
	if got := scannerFPCount() - before; got != 0 {
		t.Fatalf("总开关关闭时仍发了 %d 条", got)
	}
	if got := fpInspected.Load() - inspected; got != 0 {
		t.Fatalf("总开关关闭时仍解析了 %d 个 ClientHello", got)
	}
}

func realityFPSetup(t *testing.T) *RealityListener {
	t.Helper()
	dest := startProbeDest(t)
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	ln := startRealityProbeListener(t, dest, priv)
	ln.SetHandshakeErrorHandler(connErrorReporter{tag: "reality-in", protocol: "vless"}.realityHandshake)
	return ln
}

// REALITY 入站：认证判定之前（无 SNI 的 nmap 探测被拒）也要看到 ClientHello。
func TestScannerFPFromNmapOnRealityListener(t *testing.T) {
	newTestGuard(t)
	ln := realityFPSetup(t)
	vectors := nmapHelloVectors(t)
	inspected := fpInspected.Load()
	for i, v := range vectors {
		before := scannerFPCount()
		sendFPHello(t, ln.Addr().String(), v)
		deadline := time.Now().Add(3 * time.Second)
		for scannerFPCount() == before && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if scannerFPCount() == before {
			t.Fatalf("向量 %d 没有触发 scanner_fp", i)
		}
	}
	if got := fpInspected.Load() - inspected; got != int64(len(vectors)) {
		t.Fatalf("解析过 %d 个 ClientHello，期望 %d", got, len(vectors))
	}
}

// 带着正确 SNI 但没有认证的 Chrome 指纹（探测方换了个像样的客户端）会被拒，但不能被当成扫描工具。
func TestScannerFPSilentForChromeOnRealityListener(t *testing.T) {
	newTestGuard(t)
	ln := realityFPSetup(t)
	before, inspected := ScenarioCounts(), fpInspected.Load()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	u := utls.UClient(c, &utls.Config{ServerName: "dest.example.com", InsecureSkipVerify: true}, utls.HelloChrome_Auto)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = u.HandshakeContext(ctx)
	scenarioWait(t, ScenarioRealityReject, before, 3*time.Second) // 握手已被服务端处理过
	settle()
	if got := scannerFPCount() - before[ScenarioScannerFP]; got != 0 {
		t.Fatalf("Chrome 指纹触发了 %d 条 scanner_fp", got)
	}
	if got := fpInspected.Load() - inspected; got != 1 {
		t.Fatalf("解析过 %d 个 ClientHello，期望 1", got)
	}
}

type fpAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c fpAddrConn) RemoteAddr() net.Addr { return c.remote }

// 已有的 GetConfigForClient 照常生效，观测只是挂在前面；观测收到空输入也不会 panic。
func TestHelloObserverChainsExistingCallback(t *testing.T) {
	newTestGuard(t)
	sentinel := &tls.Config{ServerName: "sentinel"}
	calls := 0
	base := &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		calls++
		return sentinel, nil
	}}
	pipe, other := net.Pipe()
	defer pipe.Close()
	defer other.Close()
	enum := &tls.ClientHelloInfo{Conn: fpAddrConn{pipe, &net.TCPAddr{IP: net.ParseIP("198.51.100.50"), Port: 4000}}, SupportedVersions: []uint16{0x0303}}
	for i := 0; i < 64; i++ {
		enum.CipherSuites = append(enum.CipherSuites, uint16(0xc000+i))
	}

	// 两条路径都挂观测：调用方自己设了回调（原样链上），或没设（走 ALPN 兜底回调）。
	for name, cfg := range map[string]*tls.Config{"自带回调": withInboundWebALPN(base), "默认": withInboundWebALPN(&tls.Config{})} {
		before := scannerFPCount()
		got, err := cfg.GetConfigForClient(enum)
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		if name == "自带回调" && (got != sentinel || calls != 1) {
			t.Fatalf("原回调没有被原样调用：%v %d", got, calls)
		}
		deadline := time.Now().Add(time.Second)
		for scannerFPCount() == before && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if scannerFPCount() == before {
			t.Fatalf("%s：套件枚举没有触发 scanner_fp", name)
		}
	}

	observeTLSHello(nil)
	observeTLSHello(&tls.ClientHelloInfo{})
	observeRealityHello(nil, nil)
	observeRealityHello(&net.TCPAddr{IP: net.ParseIP("127.0.0.1")}, []byte{1, 0, 0})
}

// scanner_fp 的权重：一次命中不限制来源，第二次到 L2（只限未认证连接）。
func TestScannerFPWeightAndName(t *testing.T) {
	g, clk := newTestGuard(t)
	if ScenarioScannerFP.String() != "scanner_fp" {
		t.Fatalf("名字 %q", ScenarioScannerFP.String())
	}
	addr := &net.TCPAddr{IP: net.ParseIP("198.51.100.99")}
	g.signal(addr, ScenarioScannerFP, "")
	if e := entryOf(g, "198.51.100.99"); e == nil || e.levelOf(clk.now()) >= 2 {
		t.Fatalf("单次命中不该进 L2：%+v", e)
	}
	g.signal(addr, ScenarioScannerFP, "")
	if e := entryOf(g, "198.51.100.99"); e == nil || e.levelOf(clk.now()) < 2 || e.score != 2*scenarioWeights[ScenarioScannerFP] {
		t.Fatalf("两次命中应到 L2：%+v", e)
	}
}
