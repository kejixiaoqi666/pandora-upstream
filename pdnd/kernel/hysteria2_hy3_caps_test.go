package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
)

// lossyRelay 在客户端与节点之间转发 UDP；drop 打开后按概率丢「服务端→客户端」的
// QUIC 短包头包（握手不丢，只丢认证之后的数据包）。
type lossyRelay struct {
	front *net.UDPConn
	drop  atomic.Bool
	rate  float64
	lost  atomic.Int64
}

func newLossyRelay(t *testing.T, serverPort int, rate float64) *lossyRelay {
	t.Helper()
	front, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: serverPort})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close(); _ = back.Close() })
	r := &lossyRelay{front: front, rate: rate}
	var client atomic.Pointer[net.UDPAddr]
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := front.ReadFromUDP(buf)
			if err != nil {
				return
			}
			client.Store(addr)
			_, _ = back.Write(buf[:n])
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, err := back.Read(buf)
			if err != nil {
				return
			}
			if r.drop.Load() && n > 0 && buf[0]&0x80 == 0 && rand.Float64() < r.rate {
				r.lost.Add(1)
				continue
			}
			if addr := client.Load(); addr != nil {
				_, _ = front.WriteToUDP(buf[:n], addr)
			}
		}
	}()
	return r
}

func (r *lossyRelay) port() int { return r.front.LocalAddr().(*net.UDPAddr).Port }

// 下行 10% 丢包时，FEC 恢复出一部分丢的 UDP 包，收到的每个包内容都对。
func TestHY3FECRecoversDownlinkLoss(t *testing.T) {
	port := startHY3Node(t, map[string]any{"hy3_caps": "fec"})
	relay := newLossyRelay(t, port, 0.10)
	c := dialHY3(t, relay.port(), hy3client.Options{Caps: hy3wire.CapFEC, FECGroup: 4})
	if !c.Caps.Has(hy3wire.CapFEC) || c.AuthHeader.Get(hy3wire.HeaderFEC) != "k=4" {
		t.Fatalf("fec 没协商上：caps=%q fec=%q", c.Caps, c.AuthHeader.Get(hy3wire.HeaderFEC))
	}
	udp, err := c.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	// 先通一个包（会话建好），再开始丢。
	if err := udp.WriteTo([]byte("warmup"), "127.0.0.1:53"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := udp.ReadFrom(ctx); err != nil {
		t.Fatal(err)
	}
	relay.drop.Store(true)
	const total = 400
	got := map[uint32]bool{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			readCtx, readCancel := context.WithTimeout(ctx, time.Second)
			p, err := udp.ReadFrom(readCtx)
			readCancel()
			if err != nil {
				return
			}
			if len(p.Data) != 300 || !bytes.Equal(p.Data[4:], bytes.Repeat([]byte{p.Data[0] ^ 0x5A}, 296)) {
				t.Errorf("收到的包内容不对（%d 字节）", len(p.Data))
				return
			}
			got[binary.BigEndian.Uint32(p.Data)] = true
		}
	}()
	for i := uint32(0); i < total; i++ {
		data := make([]byte, 300)
		binary.BigEndian.PutUint32(data, i)
		copy(data[4:], bytes.Repeat([]byte{byte(i>>24) ^ 0x5A}, 296))
		if err := udp.WriteTo(data, "127.0.0.1:53"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	<-done
	recovered := c.FECRecovered()
	t.Logf("relay 丢 %d 个 QUIC 包，FEC 恢复 %d 个，收到 %d/%d", relay.lost.Load(), recovered, len(got), total)
	if recovered == 0 {
		t.Fatal("有丢包却一个都没恢复")
	}
	if len(got) < total*85/100 {
		t.Fatalf("只收到 %d/%d", len(got), total)
	}
}

// 失效切换：两条路径并进一个会话组，第一条断了，同一个 UDP 会话经第二条照常收发。
func TestHY3MultipathFailover(t *testing.T) {
	port := startHY3Node(t, map[string]any{"hy3_caps": "mp"})
	c := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapMultipath})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	opts := hy3client.Options{Server: "127.0.0.1:" + strconv.Itoa(port), Password: hy3TestUser, TLS: hy3TLS(), Caps: hy3wire.CapMultipath}
	if err := c.AddPath(ctx, opts); err != nil {
		t.Fatal(err)
	}
	udp, err := c.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	echo := func(msg string) {
		t.Helper()
		if err := udp.WriteTo([]byte(msg), "127.0.0.1:53"); err != nil {
			t.Fatal(err)
		}
		readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
		defer readCancel()
		p, err := udp.ReadFrom(readCtx)
		if err != nil || string(p.Data) != msg {
			t.Fatalf("%s: %q err=%v", msg, p.Data, err)
		}
	}
	echo("before")
	_ = c.QUIC(0).CloseWithError(0, "")
	time.Sleep(200 * time.Millisecond)
	echo("after-first-path-closed")
	echo("still-alive")
}

// 冗余模式：上下行都在两条路径上各走一份，收端去重，每个包只交一次。
func TestHY3MultipathRedundantDeduplicates(t *testing.T) {
	port := startHY3Node(t, map[string]any{"hy3_caps": "mp"})
	c := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapMultipath, MPRedundant: true})
	if c.AuthHeader.Get(hy3wire.HeaderMP) != hy3wire.MPRedundant {
		t.Fatal("服务端没认冗余模式")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	opts := hy3client.Options{Server: "127.0.0.1:" + strconv.Itoa(port), Password: hy3TestUser, TLS: hy3TLS(), Caps: hy3wire.CapMultipath, MPRedundant: true}
	if err := c.AddPath(ctx, opts); err != nil {
		t.Fatal(err)
	}
	udp, err := c.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	const total = 30
	for i := 0; i < total; i++ {
		if err := udp.WriteTo([]byte("pkt-"+strconv.Itoa(i)), "127.0.0.1:53"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	var got []string
	for {
		readCtx, readCancel := context.WithTimeout(ctx, 700*time.Millisecond)
		p, err := udp.ReadFrom(readCtx)
		readCancel()
		if err != nil {
			break
		}
		got = append(got, string(p.Data))
	}
	slices.Sort(got)
	if len(got) != total || len(slices.Compact(slices.Clone(got))) != total {
		t.Fatalf("应各收一次，实际 %d 个：%v", len(got), got)
	}
}

// 不带组令牌的两次连接各开一组，令牌不同（令牌按进程随机，猜不到）。
func TestHY3MultipathSeparateGroups(t *testing.T) {
	port := startHY3Node(t, map[string]any{"hy3_caps": "mp"})
	a := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapMultipath})
	b := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapMultipath})
	if a.AuthHeader.Get(hy3wire.HeaderSession) == b.AuthHeader.Get(hy3wire.HeaderSession) {
		t.Fatal("两次独立连接拿到同一个组令牌")
	}
}

// 端口池：每个用户拿到主端口与跳跃端口里的固定子集，经池里的端口能连上。
func TestHY3PortPool(t *testing.T) {
	picked := freeUDPPorts(t, 4) // 主端口加 3 个跳跃端口，一次取齐、保证不重复
	port, hops := picked[0], picked[1:]
	hopStr := ""
	for i, p := range hops {
		if i > 0 {
			hopStr += ","
		}
		hopStr += strconv.Itoa(p)
	}
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "portpool", "hop_ports": hopStr, "hop_interval": "45s"})
	c := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapPortPool})
	ports, interval, err := c.PortPool()
	if err != nil || interval != 45*time.Second {
		t.Fatalf("pool=%v interval=%v err=%v", ports, interval, err)
	}
	all := append([]int{port}, hops...)
	if len(ports) != len(all) {
		t.Fatalf("候选只有 4 个，应全给：%v", ports)
	}
	for _, p := range ports {
		if !slices.Contains(all, int(p)) {
			t.Fatalf("池里有不认识的端口 %d", p)
		}
	}
	again := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapPortPool})
	if again.AuthHeader.Get(hy3wire.HeaderPortPool) != c.AuthHeader.Get(hy3wire.HeaderPortPool) {
		t.Fatal("同一用户两次拿到的端口池不同")
	}
	viaPool := dialHY3(t, int(ports[len(ports)-1]), hy3client.Options{Caps: hy3wire.CapPortPool})
	hy3EchoRoundTrip(t, viaPool)
}

// 节点开着全部 HY3 能力，不声明能力的客户端（当普通 HY2 客户端）照常用，响应里
// 只有空的能力头，不带任何能力参数。
func TestHY3CapsIgnoredByPlainClient(t *testing.T) {
	ports := freeUDPPorts(t, 2) // 跳跃端口与主端口撞了会被去掉，portpool 就因没有跳跃端口起不来
	port, hop := ports[0], ports[1]
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "fec,mp,portpool", "hop_ports": strconv.Itoa(hop)})
	c := dialHY3(t, port, hy3client.Options{})
	if c.Caps != 0 {
		t.Fatalf("没声明能力却协商出 %q", c.Caps)
	}
	for _, h := range []string{hy3wire.HeaderFEC, hy3wire.HeaderSession, hy3wire.HeaderPortPool} {
		if c.AuthHeader.Get(h) != "" {
			t.Fatalf("普通客户端拿到了 %s", h)
		}
	}
	hy3EchoRoundTrip(t, c)
}
