package fwhelper

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestListeningTCPPorts(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 100 0 0 10 0
   2: 0100007F:C350 0100007F:01BB 01 00000000:00000000 00:00000000 00000000     0        0 3 1 0000000000000000 100 0 0 10 0
   3: 00000000:0000 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 4 1 0000000000000000 100 0 0 10 0
   garbage
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 5 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 6 1 0000000000000000 100 0 0 10 0
`
	if err := os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(tcp), 0o644); err != nil {
		t.Fatal(err)
	}
	// 没有 tcp6 文件：内核没开 IPv6，不算错
	got, err := ListeningTCPPorts(root)
	if err != nil || len(got) != 2 || got[0] != 22 || got[1] != 8080 {
		t.Fatalf("只认 LISTEN 状态、端口 0 不算，得到 %v %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, "net", "tcp6"), []byte(tcp6), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = ListeningTCPPorts(root)
	if err != nil || len(got) != 3 || got[0] != 22 || got[1] != 443 || got[2] != 8080 {
		t.Fatalf("两个文件合并去重：%v %v", got, err)
	}
	if _, err := ListeningTCPPorts(filepath.Join(root, "nope")); err == nil {
		t.Fatal("tcp 读不到应是错误")
	}
}

func TestListeningTCPPortsRealProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上有 /proc/net/tcp")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	got, err := ListeningTCPPorts("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p == port {
			return
		}
	}
	t.Fatalf("真实 /proc 里应能看到刚开的监听端口 %d：%v", port, got)
}

// --- 真 nft 集成：在新的网络命名空间里跑，不碰宿主的防火墙。非 root、没有 nft、不能 unshare 时跳过。 ---

// inNetns 在一个锁定的 OS 线程里 unshare 出新的网络命名空间并运行 fn；fork 出的 nft 继承这个线程的命名空间。
//
// 关键约束：**结束时必须切回原来的命名空间再 UnlockOSThread**。早先的写法是「不解锁，让线程随 goroutine 丢弃」，
// 但 Go 运行时会把这条 M 收进线程池复用，之后任何被调度到它上面的测试都在那个已 unshare 的命名空间里跑——
// 表现为「刚开的监听端口在 /proc/net/tcp 里看不见」（`TestListeningTCPPortsRealProc` 在 -race 下偶发失败，
// 长期被当成无关 flaky）。现在保存 /proc/self/ns/net 的句柄，跑完 setns 回去。
func inNetns(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("需要 Linux root")
	}
	if FindNft() == "" {
		t.Skip("没有 nft")
	}
	done := make(chan struct{})
	skip := ""
	go func() {
		defer close(done)
		runtime.LockOSThread()
		restored := false
		defer func() {
			// 只有确实切回了宿主命名空间才解锁，否则线程会带着 unshare 的命名空间回到线程池。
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
		if err := unshareNet(); err != nil {
			skip, restored = "不能 unshare 网络命名空间："+err.Error(), true
			return
		}
		defer func() {
			if err := setNetns(int(orig.Fd())); err != nil {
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

func realHelper(t *testing.T, listening ...uint16) (*Helper, func(Rules)) {
	t.Helper()
	dir := t.TempDir()
	h := &Helper{
		RulesFile: filepath.Join(dir, "rules.json"), StatusFile: filepath.Join(dir, "status.json"),
		ScannersFile: filepath.Join(dir, "scanners.json"), StateDir: dir,
		Runner:    ExecRunner{Bin: FindNft()},
		Now:       func() time.Time { return testNow },
		Listening: func() ([]uint16, error) { return listening, nil },
	}
	write := func(r Rules) {
		if err := os.WriteFile(h.RulesFile, mustJSON(t, r), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := h.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return h, write
}

var expiresRe = regexp.MustCompile(`\s*expires [0-9a-z]+`)

// stableList 是整张表的文本，去掉会随时间变化的剩余时间。
func stableList(t *testing.T) string {
	t.Helper()
	return expiresRe.ReplaceAllString(nftOut(t, "list", "table", "inet", TableName), "")
}

func nftOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command(FindNft(), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("nft %v：%v\n%s", args, err, out)
	}
	return string(out)
}

func TestRealNftApplyIsAtomicAndKeepsDetectionState(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		h, write := realHelper(t)
		r := baseRules()
		write(r)
		if st := h.readStatus(); !st.OK || !st.Applied {
			t.Fatalf("首次应用失败：%+v", st)
		}
		out := nftOut(t, "list", "table", "inet", TableName)
		for _, want := range []string{"203.0.113.0/24", "198.51.100.0/24", "443", "8443", "scan_flagged", "tcp dport != @served"} {
			if !strings.Contains(out, want) {
				t.Errorf("表里应有 %q", want)
			}
		}
		// 模拟已经标记过一个扫描器，再换一份规则：已标记的来源要保留
		nftOut(t, "add", "element", "inet", TableName, "scanners4", "{ 192.0.2.99 timeout 600s }")
		r.Seq = 8
		r.Deny = append(r.Deny, Deny{Prefix: "192.0.2.0/25", ExpiresUnix: exp(3600)})
		write(r)
		if st := h.readStatus(); !st.OK || !st.Applied || st.Reset || st.Seq != 8 {
			t.Fatalf("换规则应原地替换：%+v", st)
		}
		if out := nftOut(t, "list", "set", "inet", TableName, "scanners4"); !strings.Contains(out, "192.0.2.99") {
			t.Errorf("换规则不该丢已标记的来源：\n%s", out)
		}
		if out := nftOut(t, "list", "set", "inet", TableName, "deny4"); !strings.Contains(out, "192.0.2.0/25") {
			t.Errorf("新 deny 应生效：\n%s", out)
		}
		// 再换成参数不同的规则：集合定义不变，不会触发重建
		r.Seq = 9
		r.Scan.FastRate, r.Scan.TTLSec = 50, 120
		write(r)
		if st := h.readStatus(); !st.OK || st.Reset {
			t.Fatalf("改参数不该触发重建：%+v", st)
		}
		// 关闭：表被删掉
		r.Enabled = false
		write(r)
		if exists, _ := (ExecRunner{Bin: FindNft()}).TableExists(context.Background()); exists {
			t.Error("关闭后表应被删除")
		}
	})
}

// 放行名单可以很宽（内网、唯一本地地址段 fc00::/7，甚至整个地址族）：真 nft 必须认，而且和窄的前缀并存时不冲突。
func TestRealNftWideNeverBlock(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		h, write := realHelper(t)
		r := baseRules()
		r.NeverBlock = []string{"10.0.0.0/8", "10.1.0.0/16", "fc00::/7", "fd00:1::/32", "172.16.0.0/12", "0.0.0.0/1", "::/0"}
		write(r)
		if st := h.readStatus(); !st.OK || !st.Applied {
			t.Fatalf("宽的放行前缀应能应用：%+v", st)
		}
		for _, set := range []string{"never4", "never6"} {
			out := nftOut(t, "list", "set", "inet", TableName, set)
			if !strings.Contains(out, "elements") {
				t.Errorf("%s 里应有元素：\n%s", set, out)
			}
		}
		if out := nftOut(t, "list", "set", "inet", TableName, "never6"); !strings.Contains(out, "::/0") {
			t.Errorf("::/0 应原样在集合里：\n%s", out)
		}
	})
}

func TestRealNftBadFileKeepsRunningRules(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		h, write := realHelper(t)
		write(baseRules())
		before := stableList(t)
		for _, bad := range []string{
			`{"version":1,"enabled":true,"served_ports":[443],"deny":[{"prefix":"10.0.0.0/7","ttl_sec":60}]}`,
			`not json`,
			`{"version":1,"enabled":true,"served_ports":[443],"never_block":["1.0.0.0/8\nflush ruleset"]}`,
		} {
			if err := os.WriteFile(h.RulesFile, []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if st := h.readStatus(); st.OK {
				t.Errorf("坏文件应被拒绝：%s", bad)
			}
			if after := stableList(t); after != before {
				t.Fatalf("坏文件不该改变内核里的规则：\n%s\n----\n%s", before, after)
			}
		}
	})
}

func TestRealNftIncompatibleTableIsRebuilt(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		// 一张同名但集合类型不同的旧表（比如别的版本留下的）：nft 的 add 对已存在的集合不报错也不改，
		// 但规则引用类型对不上的集合时整份脚本的干跑会失败，这时才走整体重建。
		nftOut(t, "add", "table", "inet", TableName)
		nftOut(t, "add", "set", "inet", TableName, "scanners4", "{ type ipv6_addr; flags dynamic,timeout; timeout 5m; }")
		h, write := realHelper(t)
		write(baseRules())
		if st := h.readStatus(); !st.OK || !st.Reset || !st.Applied {
			t.Fatalf("类型不一致应整体重建：%+v", st)
		}
		if out := nftOut(t, "list", "set", "inet", TableName, "scanners4"); !strings.Contains(out, "ipv4_addr") {
			t.Errorf("重建后应是新定义：\n%s", out)
		}
	})
}

// 真流量：回环上的连接经 prerouting 钩子，deny / never-block / 端口扫描标记都要按预期起作用。
func TestRealNftTrafficBehaviour(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		// 443 是节点的服务端口；2222 是本机别的服务（比如 ssh），只在「本机监听端口」里、不在规则文件里
		for _, addr := range []string{"127.0.0.1:443", "127.0.0.1:2222"} {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					c.Close()
				}
			}()
		}
		dial := func(port string) error {
			c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 300*time.Millisecond)
			if err == nil {
				c.Close()
			}
			return err
		}
		scanFlagged := func() bool {
			out, _ := exec.Command(FindNft(), "list", "set", "inet", TableName, "scanners4").CombinedOutput()
			return strings.Contains(string(out), "127.0.0.1")
		}
		hammer := func() {
			for p := 10000; p < 10060; p++ {
				_ = dial(strconv.Itoa(p))
			}
		}
		_, write := realHelper(t, 443, 2222)

		// 1. 打没监听的端口会被标记，但不丢包（判定只看源地址，可被伪造），服务端口照常通
		r := Rules{Version: Version, Enabled: true, ServedPorts: []int{443}, Scan: DefaultScan()}
		write(r)
		hammer()
		if !scanFlagged() {
			t.Fatal("对 60 个没监听的端口发 SYN 应被标记")
		}
		// 2. 已标记的来源再写一遍规则（重新应用）也照样能连
		write(r)
		for _, p := range []string{"443", "2222"} {
			if err := dial(p); err != nil {
				t.Fatalf("扫描标记只标不丢，%s 应通：%v", p, err)
			}
		}
		// 3. never-block 先放行：重新开始，打再多没监听的端口也不标记、不丢
		nftOut(t, "flush", "set", "inet", TableName, "scanners4")
		nftOut(t, "flush", "set", "inet", TableName, "fast4")
		nftOut(t, "flush", "set", "inet", TableName, "slow4")
		r.NeverBlock = []string{"127.0.0.0/8"}
		write(r)
		hammer()
		if scanFlagged() {
			t.Fatal("never-block 里的来源不该被标记")
		}
		if err := dial("443"); err != nil {
			t.Fatalf("never-block 的来源应通：%v", err)
		}
		// 4. deny 前缀：新连接被丢；never-block 在前，所以先去掉 never-block
		r.NeverBlock = nil
		r.Scan.Enabled = false
		r.Deny = []Deny{{Prefix: "127.0.0.0/8", ExpiresUnix: exp(600)}}
		write(r)
		if err := dial("443"); err == nil {
			t.Fatal("deny 的来源连节点服务端口应被丢")
		}
		if err := dial("2222"); err != nil {
			t.Fatalf("deny 只管节点的服务端口，本机别的服务应通：%v", err)
		}
		// 5. 撤掉 deny 立刻恢复
		r.Deny = nil
		write(r)
		if err := dial("443"); err != nil {
			t.Fatalf("撤掉 deny 后应恢复：%v", err)
		}
	})
}
