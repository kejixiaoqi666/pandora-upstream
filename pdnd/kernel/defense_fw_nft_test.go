//go:build linux

package kernel

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/fwhelper"
)

// 真内核端到端（DEF-503）：节点桥接合成规则文件 → 真助手应用到真 nft 表 → 真 TCP 连接按预期被放行或丢弃。
// 在新的网络命名空间里跑，不碰宿主防火墙；需要 Linux root 与 nft，否则跳过（所以变异检查与 CI 要在 root 下跑）。

// inNetnsFW 在锁定的 OS 线程里 unshare 出新的网络命名空间并运行 fn；fork 出的 nft 继承这条线程的命名空间。
//
// 结束时必须切回原命名空间再 UnlockOSThread，不能让「带着 unshare 命名空间的 M」回到 Go 的线程池：
// 之后任何被调度到它上面的测试都会在错误的命名空间里跑（`TestListeningTCPPortsRealProc` 曾因此长期偶发失败）。
// 与 `fwhelper/nft_test.go` 的 `inNetns` 是同一份逻辑，改一处要同步另一处。
func inNetnsFW(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("需要 Linux root")
	}
	if fwhelper.FindNft() == "" {
		t.Skip("没有 nft")
	}
	done := make(chan struct{})
	skip := ""
	go func() {
		defer close(done)
		runtime.LockOSThread()
		restored := false
		defer func() {
			if restored {
				runtime.UnlockOSThread()
			}
		}()
		orig, err := os.Open("/proc/self/ns/net")
		if err != nil {
			skip, restored = "打不开 /proc/self/ns/net："+err.Error(), true
			return
		}
		defer orig.Close()
		if err := syscall.Unshare(syscall.CLONE_NEWNET); err != nil {
			skip, restored = "不能 unshare 网络命名空间："+err.Error(), true
			return
		}
		defer func() {
			if err := unix.Setns(int(orig.Fd()), unix.CLONE_NEWNET); err != nil {
				skip = "切不回原命名空间：" + err.Error()
				return
			}
			restored = true
		}()
		if out, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
			skip = "拉不起 lo：" + string(out)
			return
		}
		fn(t)
	}()
	<-done
	if skip != "" {
		t.Skip(skip)
	}
}

func fwIPAdd(t *testing.T, ips ...string) {
	t.Helper()
	for _, ip := range ips {
		if out, err := exec.Command("ip", "addr", "add", ip+"/32", "dev", "lo").CombinedOutput(); err != nil {
			t.Fatalf("加地址 %s：%v\n%s", ip, err, out)
		}
	}
}

func fwListen(t *testing.T, port int) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return ln
}

// fwDial 从指定的源地址连目的地址的端口；连得上返回 nil。
func fwDial(src, dst string, port int) error {
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}, Timeout: 300 * time.Millisecond}
	c, err := d.Dial("tcp", net.JoinHostPort(dst, strconv.Itoa(port)))
	if err == nil {
		c.Close()
	}
	return err
}

func TestKernelFirewallEndToEnd(t *testing.T) {
	inNetnsFW(t, func(t *testing.T) {
		const (
			server  = "198.51.100.1"
			scanner = "198.51.100.10"
			legit   = "198.51.100.20" // 认证成功过的用户
			other   = "198.51.100.30" // 普通的新用户，没认证过
			denied  = "198.51.100.40" // 面板下发了 L4 规则
		)
		fwIPAdd(t, server, scanner, legit, other, denied)
		fwListen(t, 443)  // 节点的入站
		fwListen(t, 2222) // 宿主上别的服务（比如 ssh）：节点不知道，只有助手从 /proc 看得到
		fwListen(t, 8080)

		cfgDir := t.TempDir()
		now := time.Now()
		var entries []defrules.Entry
		var good []netip.Addr
		var flaggedEmitted []netip.Addr
		b := &fwBridge{
			rulesFile:    filepath.Join(cfgDir, "rules.json"),
			statusFile:   filepath.Join(cfgDir, "status.json"),
			scannersFile: filepath.Join(cfgDir, "scanners.json"),
			now:          func() time.Time { return now },
			served:       func() []int { return []int{443} },
			good:         func() []netip.Addr { return good },
			entries:      func(time.Time) []defrules.Entry { return entries },
			emit:         func(a netip.Addr) { flaggedEmitted = append(flaggedEmitted, a) },
			log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		b.init()
		helper := &fwhelper.Helper{
			RulesFile: b.rulesFile, StatusFile: b.statusFile, ScannersFile: b.scannersFile, StateDir: cfgDir,
			Runner:    fwhelper.ExecRunner{Bin: fwhelper.FindNft()},
			Now:       func() time.Time { return now },
			Listening: func() ([]uint16, error) { return fwhelper.ListeningTCPPorts("/proc") },
		}
		apply := func() {
			t.Helper()
			b.tick()
			if err := helper.Run(context.Background()); err != nil {
				t.Fatalf("助手运行：%v", err)
			}
		}
		withDefense(t, nil, func(c *DefenseConfig) {
			c.KernelFW = true
			c.Levels[LevelL4], c.Levels[LevelL5] = DefenseEnforce, DefenseEnforce
		})
		hammer := func(src string) {
			for p := 10000; p < 10060; p++ {
				_ = fwDial(src, server, p)
			}
		}
		mustConnect := func(src string, ports ...int) {
			t.Helper()
			for _, p := range ports {
				if err := fwDial(src, server, p); err != nil {
					t.Errorf("%s → %d 应该能连上：%v", src, p, err)
				}
			}
		}
		mustDrop := func(src string, ports ...int) {
			t.Helper()
			for _, p := range ports {
				if err := fwDial(src, server, p); err == nil {
					t.Errorf("%s → %d 应该被丢弃", src, p)
				}
			}
		}

		good = []netip.Addr{netip.MustParseAddr(legit)}
		apply()
		st := readStatusFile(t, b.statusFile)
		if !st.OK || !st.Applied {
			t.Fatalf("首次应用失败：%+v", st)
		}
		mustConnect(other, 443, 2222, 8080)

		// 1. 来自第二台机器的扫描：打一批没监听的端口，被内核标记、发出 syn_scan 信号；内核里只标记不丢
		// （判定只看 SYN 的源地址，能伪造源地址的人可以把任意来源标成扫描器），服务端口和宿主上的 ssh 照常能连
		hammer(scanner)
		now = now.Add(time.Minute)
		apply()
		apply() // 第二次：快照已写出，桥接读到并发信号
		if len(flaggedEmitted) != 1 || flaggedEmitted[0] != netip.MustParseAddr(scanner) {
			t.Fatalf("应只为扫描者发一条 syn_scan：%v", flaggedEmitted)
		}
		mustConnect(scanner, 443, 2222, 8080)

		// 2. 同一台机器上别的用户不受影响：新用户、宿主别的服务；连服务端口再多次也不会被当成扫描
		mustConnect(other, 443, 2222, 8080)
		for i := 0; i < 120; i++ {
			if err := fwDial(other, server, 443); err != nil {
				t.Fatalf("普通用户反复连服务端口不该被标记：第 %d 次：%v", i, err)
			}
		}
		now = now.Add(time.Minute)
		apply()
		apply()
		if len(flaggedEmitted) != 1 {
			t.Fatalf("普通用户不该被标记：%v", flaggedEmitted)
		}

		// 3. 认证成功过的用户：即使对着没监听的端口乱撞（比如端口被占用重试）也不会被标记、不会被丢
		hammer(legit)
		now = now.Add(time.Minute)
		apply()
		apply()
		mustConnect(legit, 443, 2222, 8080)
		if len(flaggedEmitted) != 1 {
			t.Fatalf("认证过的用户不该被标记：%v", flaggedEmitted)
		}

		// 3b. 本机回环永远放行：对着没监听的端口乱撞也不会被标记，连服务端口照常通
		for p := 10000; p < 10060; p++ {
			_ = fwDial("127.0.0.1", "127.0.0.1", p)
		}
		now = now.Add(time.Minute)
		apply()
		apply()
		if len(flaggedEmitted) != 1 {
			t.Fatalf("本机回环不该被标记：%v", flaggedEmitted)
		}
		if err := fwDial("127.0.0.1", "127.0.0.1", 443); err != nil {
			t.Fatalf("本机回环应通：%v", err)
		}

		// 4. 面板下发的 L4 规则：新连接被丢；撤掉后恢复
		entries = []defrules.Entry{{ID: 1, Level: 4, Prefix: netip.MustParsePrefix(denied + "/32"), Deadline: now.Add(time.Hour)}}
		now = now.Add(fwMinWrite)
		apply()
		mustDrop(denied, 443)
		mustConnect(denied, 2222, 8080) // deny 只管节点的服务端口，宿主上别的服务不受影响
		mustConnect(other, 443)
		entries = nil
		now = now.Add(fwMinWrite)
		apply()
		mustConnect(denied, 443, 2222)

		// 5. 规则网段把认证过的用户也包进去：认证过的仍然放行（never-block 在 deny 前面），同网段其他人被丢
		// 同一份规则里还有 127.0.0.0/8（面板规则的前缀下限允许这么宽）：本机回环仍然放行
		entries = []defrules.Entry{
			{ID: 2, Level: 4, Prefix: netip.MustParsePrefix("198.51.100.0/24"), Deadline: now.Add(time.Hour)},
			{ID: 6, Level: 4, Prefix: netip.MustParsePrefix("127.0.0.0/8"), Deadline: now.Add(time.Hour)},
		}
		now = now.Add(fwMinWrite)
		apply()
		mustConnect(legit, 443, 2222)
		mustDrop(other, 443)
		mustDrop(denied, 443)
		if err := fwDial("127.0.0.1", "127.0.0.1", 443); err != nil {
			t.Fatalf("deny 覆盖 127.0.0.0/8 时本机回环仍应通：%v", err)
		}

		// 6. 只观察的规则与 monitor 级别不进内核
		entries = []defrules.Entry{{ID: 3, Level: 4, Prefix: netip.MustParsePrefix("198.51.100.0/24"), Reason: defrules.ReasonObserve, Deadline: now.Add(time.Hour)}}
		now = now.Add(fwMinWrite)
		apply()
		mustConnect(other, 443)
		mustConnect(denied, 443)

		// 7. 总开关降到 monitor：规则也不丢
		SetDefenseConfig(func() DefenseConfig {
			c := *CurrentDefenseConfig()
			c.Master = DefenseMonitor
			return c
		}())
		entries = []defrules.Entry{{ID: 4, Level: 4, Prefix: netip.MustParsePrefix("198.51.100.0/24"), Deadline: now.Add(time.Hour)}}
		now = now.Add(fwMinWrite)
		apply()
		mustConnect(scanner, 443, 2222)
		mustConnect(other, 443)

		// 8. 关闭内核层：表被拆掉
		c := *CurrentDefenseConfig()
		c.KernelFW = false
		SetDefenseConfig(c)
		now = now.Add(fwMinWrite)
		apply()
		if exists, _ := (fwhelper.ExecRunner{Bin: fwhelper.FindNft()}).TableExists(context.Background()); exists {
			t.Fatal("关闭内核层后表应被删除")
		}
		mustConnect(scanner, 443, 2222)
	})
}

// TestKernelFirewallRealMasscan 用**真的 masscan** 打没监听的端口，试图验证整条链：
// 真 SYN 风暴 → nft 检测集合 → 助手导出 scanners.json → 节点桥接发出 syn_scan 信号 → 来源进 L2。
// 前面的 TestKernelFirewallEndToEnd 里的 hammer 是循环 Dial，不是真实扫描器；这条补的就是那个缺口。
//
// 结构：**服务端留在宿主命名空间**（nft 表就建在这里），扫描方单独一个命名空间用 veth 连过来。
// 不能让 masscan 和 nft 表待在同一个命名空间的 veth 对两端——那种拓扑下包走不出真实链路。
//
// **已知环境限制（2026-11-01 实测）**：WSL2 的 veth 上 masscan 以千pps 发包时，SYN 大量丢在链路层
// （tcpdump 抓到几十个，挂在 prerouting 的计数器只看到个位数）。所以在拿不到足够标记时这条**跳过**并在
// 消息里说明原因，不用「工具没跑通」冒充「扫描被正确处理」。内核层的证据由
// TestKernelFirewallEndToEnd 与 fwhelper 的 TestRealNftApplyIsAtomicAndKeepsDetectionState 承担。
//
// 另一个坑：测试网段不能用 10/8、192.168/16、172.16/12——它们在 never-block 里会被直接放行，
// 扫描自然什么都不会标。这里用 RFC 2544 的 198.18.0.0/15。
func TestKernelFirewallRealMasscan(t *testing.T) {
	if _, err := exec.LookPath("masscan"); err != nil {
		t.Skip("没有 masscan")
	}
	if os.Geteuid() != 0 || fwhelper.FindNft() == "" {
		t.Skip("需要 root 与 nft")
	}
	const (
		server  = "198.18.0.1" // 宿主侧 veth；不能用 10/8、192.168/16 等，它们在 never-block 里会被直接放行
		scanner = "198.18.0.2" // 扫描方（RFC 2544 基准段，不在 never-block 里）
	)
	ns := "pdmasscan-" + strconv.Itoa(os.Getpid())
	delNS := func() { _ = exec.Command("ip", "netns", "del", ns).Run() }
	delLink := func() { _ = exec.Command("ip", "link", "del", "pdmass0").Run() }
	delNS()
	delLink()
	t.Cleanup(delNS)
	t.Cleanup(delLink)
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Skipf("搭不起隔离网络（%s %v）：%v\n%s", name, args, err, out)
		}
	}
	run("ip", "netns", "add", ns)
	run("ip", "link", "add", "pdmass0", "type", "veth", "peer", "name", "pdmass1")
	run("ip", "link", "set", "pdmass1", "netns", ns)
	run("ip", "addr", "add", server+"/24", "dev", "pdmass0")
	run("ip", "link", "set", "pdmass0", "up")
	run("ip", "netns", "exec", ns, "ip", "addr", "add", scanner+"/24", "dev", "pdmass1")
	run("ip", "netns", "exec", ns, "ip", "link", "set", "pdmass1", "up")
	run("ip", "netns", "exec", ns, "ip", "link", "set", "lo", "up")
	fwListen(t, 443) // 节点入站；其余端口都没人听

	cfgDir := t.TempDir()
	now := time.Now()
	var emitted []netip.Addr
	var good []netip.Addr
	b := &fwBridge{
		rulesFile:    filepath.Join(cfgDir, "rules.json"),
		statusFile:   filepath.Join(cfgDir, "status.json"),
		scannersFile: filepath.Join(cfgDir, "scanners.json"),
		now:          func() time.Time { return now },
		served:       func() []int { return []int{443} },
		good:         func() []netip.Addr { return good },
		entries:      func(time.Time) []defrules.Entry { return nil },
		emit:         func(a netip.Addr) { emitted = append(emitted, a) },
		log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	b.init()
	helper := &fwhelper.Helper{
		RulesFile: b.rulesFile, StatusFile: b.statusFile, ScannersFile: b.scannersFile, StateDir: cfgDir,
		Runner:    fwhelper.ExecRunner{Bin: fwhelper.FindNft()},
		Now:       func() time.Time { return now },
		Listening: func() ([]uint16, error) { return fwhelper.ListeningTCPPorts("/proc") },
	}
	withDefense(t, nil, func(c *DefenseConfig) {
		c.KernelFW = true
		c.Levels[LevelL4], c.Levels[LevelL5] = DefenseEnforce, DefenseEnforce
	})
	apply := func() {
		t.Helper()
		b.tick()
		if err := helper.Run(context.Background()); err != nil {
			t.Fatalf("助手运行：%v", err)
		}
	}
	apply() // 先把检测集合装上

	// 真 masscan，在扫描方命名空间里跑。降低速率换更少的链路层丢包；--router-mac 跳过 ARP
	// （邻居在另一个命名空间里解析不到）。
	scanCtx, scanCancel := context.WithTimeout(context.Background(), 30*time.Second)
	args := []string{"netns", "exec", ns, "masscan", "-p", "20000-20200", "--rate", "200",
		"--source-ip", scanner, "--interface", "pdmass1", "--source-mac", "02:11:22:33:44:66",
		"--router-mac", "02:11:22:33:44:55", "--wait", "1", server}
	out, err := exec.CommandContext(scanCtx, "ip", args...).CombinedOutput()
	scanCancel()
	t.Logf("masscan：%v\n%s", err, out)
	// 扫描器没真的发包时这条用例什么都没证明——不能让「工具报错」冒充「扫描被正确处理」。
	if !strings.Contains(string(out), "Scanning 1 hosts") {
		t.Fatalf("masscan 没真跑起来，这条用例什么都没证明：\n%s", out)
	}

	// 等助手下一轮把标记导出来，再看桥接有没有把它转成信号。
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && len(emitted) == 0 {
		time.Sleep(300 * time.Millisecond)
		now = now.Add(fwMinWrite) // 越过最短写入间隔
		apply()
	}
	if len(emitted) == 0 {
		// WSL2 的 veth 上 masscan 的 SYN 大量丢在链路层（实测：tcpdump 抓到几十个，
		// 挂在 prerouting 的计数器只看到个位数），样本不够时不冒充结论。
		st, _ := os.ReadFile(b.scannersFile)
		t.Skipf("本轮 masscan 的 SYN 没能以内核层可见的数量到达（WSL2 veth 的链路层丢包）；"+
			"内核层证据由 TestKernelFirewallEndToEnd 与 fwhelper 的真 nft 用例承担；scanners.json=%s", st)
	}
	found := false
	for _, a := range emitted {
		if a == netip.MustParseAddr(scanner) {
			found = true
		}
	}
	if !found {
		t.Fatalf("被标记的应是扫描方 %s，实际 %v", scanner, emitted)
	}
	// 来源进了 L2（syn_scan 权重 30，一次到降级）。
	if lvl := levelOfSource(defaultSourceGuard, scanner); lvl < 2 {
		t.Fatalf("被标记的扫描方应到 L2，实际 L%d", lvl)
	}
}

func readStatusFile(t *testing.T, path string) fwhelper.Status {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读状态文件：%v", err)
	}
	var st fwhelper.Status
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("解析状态文件：%v\n%s", err, data)
	}
	return st
}
