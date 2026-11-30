//go:build linux

package kernel

import (
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// fd 耗尽演练（候选 ④）。scripted 的 EMFILE 用例只管 accept 循环的退避；这里压低真实的
// RLIMIT_NOFILE，让两条路都真的撞上 EMFILE：
//   - 已接进来的连接发请求头时上游拨号拿不到 socket：连接干净地失败（客户端读到结束），
//     会话、goroutine 不滞留；拨出去了的在限制恢复后照常转发；
//   - 新连接到达时 accept 拿不到 fd：退避等待，限制恢复后这条连接被接进来、照常转发。
//
// 客户端、回声上游与 pdnd 在同一进程、共用同一个限制，所以只能靠「先建好再压低」来决定
// 谁先撞上。
func TestChaosFDExhaustion(t *testing.T) {
	var proto lifecycleProto
	for _, p := range lifecycleProtos() {
		if p.name == "trojan" {
			proto = p
		}
	}
	echo := startLifecycleEcho(t, false)
	user := proto.user(0)
	c, port, tag := startLifecycleCore(t, proto, []core.User{user})
	time.Sleep(50 * time.Millisecond)

	var orig syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &orig); err != nil {
		t.Fatal(err)
	}
	restore := func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &orig) }
	defer restore()
	lower := func(headroom int) {
		t.Helper()
		// openFDs 列目录时自己也占一个 fd，列完即关，所以实际打开数要减一。
		lim := syscall.Rlimit{Cur: uint64(openFDs() - 1 + headroom), Max: orig.Max}
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
			t.Fatalf("压低 RLIMIT_NOFILE: %v", err)
		}
	}
	trojanHeader := func(target *net.TCPAddr) []byte {
		header := []byte(trojanPasswordProof(user.UUID) + "\r\n")
		header = append(header, 1, 1)
		header = append(header, target.IP.To4()...)
		return append(header, byte(target.Port>>8), byte(target.Port), '\r', '\n')
	}
	baseG := goroutines()

	// 一、上游拨号撞 EMFILE：先接进 8 条、不发请求头，再把限制压到一个不剩。
	// 失败的连接一关就腾出 fd，会被后面的拨号或回声上游的 accept 抢走，所以哪几条失败
	// 不确定；确定的是：至少第一条拨不出去，而且限制恢复之后每条都要么已被干净关掉、
	// 要么照常转发，没有一条悬着。
	const n = 8
	pending := make([]net.Conn, 0, n)
	for i := 0; i < n; i++ {
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, conn)
	}
	time.Sleep(100 * time.Millisecond) // 等 pdnd 都 accept 进来
	lower(0)
	for _, conn := range pending {
		if _, err := conn.Write(trojanHeader(echo.addr())); err != nil {
			t.Fatal(err)
		}
	}
	closed := make([]bool, n)
	ok, why := waitFor(3*time.Second, func() (bool, string) {
		got := 0
		for i, conn := range pending {
			if closed[i] {
				got++
				continue
			}
			_ = conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
			_, err := conn.Read(make([]byte, 1))
			if ne, isNet := err.(net.Error); err != nil && !(isNet && ne.Timeout()) {
				closed[i] = true
				got++
			}
		}
		return got > 0, fmt.Sprintf("被关掉的连接数=%d", got)
	})
	if !ok {
		restore()
		t.Fatalf("限制压到零之后应至少有一条连接因上游拨号 EMFILE 被关掉：%s", why)
	}
	restore()
	for i, conn := range pending {
		_ = conn.SetReadDeadline(time.Time{})
		if closed[i] {
			continue
		}
		if err := echoOnce(conn, fmt.Sprintf("survivor-%d", i)); err != nil {
			t.Fatalf("第 %d 条拨号成功了，限制恢复后应照常转发：%v", i, err)
		}
	}
	for _, conn := range pending {
		_ = conn.Close()
	}
	ok, why = waitFor(3*time.Second, func() (bool, string) {
		live := c.liveSessionsForTest(tag)
		g := goroutines()
		return live == 0 && g <= baseG+4, fmt.Sprintf("会话=%d goroutine=%d(基线 %d)", live, g, baseG)
	})
	if !ok {
		t.Fatalf("连接全关之后没有释放干净：%s", why)
	}

	// 二、accept 撞 EMFILE：只留 1 个 fd 给客户端自己的 socket，连接在内核里完成握手、
	// pdnd 的 accept 拿不到 fd 进入退避；恢复限制后它应被接进来并正常转发。
	lower(1)
	late, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		restore()
		t.Fatalf("客户端自己的拨号应成功（握手在内核完成）：%v", err)
	}
	defer late.Close()
	time.Sleep(300 * time.Millisecond) // 让 accept 循环撞上 EMFILE、进入退避
	restore()
	if _, err := late.Write(trojanHeader(echo.addr())); err != nil {
		t.Fatal(err)
	}
	if err := echoOnce(late, "after-emfile"); err != nil {
		t.Fatalf("限制恢复后这条连接应被接进来并正常转发：%v", err)
	}

	// 三、恢复之后新连接照常。
	conn, err := proto.dial(port, user, echo.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := echoOnce(conn, "recovered"); err != nil {
		t.Fatal(err)
	}
}
