//go:build linux

package udpbatch

import (
	"bytes"
	"github.com/pion/transport/v5/stdnet"
	"net"
	"testing"
	"time"
)

func listenBatch(t *testing.T) net.PacketConn {
	t.Helper()
	raw, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc := Wrap("udp4", raw)
	if _, ok := pc.(*batchConn); !ok {
		t.Fatal("没有包上批量层")
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func TestBatchConnDeliversAllPacketsIntact(t *testing.T) {
	a, b := listenBatch(t), listenBatch(t)
	const total = 600
	payload := func(i int) []byte {
		p := bytes.Repeat([]byte{byte(i)}, 100+i%900)
		p[0], p[1] = byte(i>>8), byte(i)
		return p
	}
	go func() {
		for i := 0; i < total; i++ {
			if _, err := a.WriteTo(payload(i), b.LocalAddr()); err != nil {
				return
			}
			if i%25 == 24 {
				time.Sleep(time.Millisecond) // 不压垮回环的接收缓冲
			}
		}
	}()
	_ = b.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 2048)
	got := 0
	for got < total {
		n, addr, err := b.ReadFrom(buf)
		if err != nil {
			t.Fatalf("收到 %d/%d 个后出错：%v", got, total, err)
		}
		i := int(buf[0])<<8 | int(buf[1])
		if !bytes.Equal(buf[:n], payload(i)) {
			t.Fatalf("第 %d 个报文内容不符", i)
		}
		if addr.String() != a.LocalAddr().String() {
			t.Fatalf("源地址 %v，应为 %v", addr, a.LocalAddr())
		}
		got++
	}
}

func TestBatchConnAddrPortPathAndGrowth(t *testing.T) {
	a, b := listenBatch(t), listenBatch(t)
	bc := b.(*batchConn)
	EnlargeBuffers(bc) // 一口气发 300 个，默认接收缓冲（约 277 个小包）装不下
	dst := b.LocalAddr().(*net.UDPAddr).AddrPort()
	const total = 300
	for i := 0; i < total; i++ {
		if _, err := a.(*batchConn).WriteToAddrPort([]byte{byte(i), 1, 2, 3}, dst); err != nil {
			t.Fatal(err)
		}
	}
	_ = b.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	for i := 0; i < total; i++ {
		n, ap, err := bc.ReadFromAddrPort(buf)
		if err != nil || n != 4 || !ap.IsValid() {
			t.Fatalf("第 %d 个：n=%d ap=%v err=%v", i, n, ap, err)
		}
	}
	if len(bc.rmsgs) < 2 {
		t.Fatalf("积压后收批应已增大，实际 %d", len(bc.rmsgs))
	}
}

func TestBatchConnCloseUnblocksReadAndWrite(t *testing.T) {
	a := listenBatch(t)
	done := make(chan error, 1)
	go func() { _, _, err := a.ReadFrom(make([]byte, 16)); done <- err }()
	time.Sleep(50 * time.Millisecond)
	_ = a.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("关闭后读应报错")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("关闭后读没有返回")
	}
	if _, err := a.WriteTo([]byte("x"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}); err == nil {
		t.Fatal("关闭后写应报错")
	}
}

func TestNetWrapsListenPacketAndListenUDP(t *testing.T) {
	std, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	n := Net(std)
	pc, err := n.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, ok := pc.(*batchConn); !ok {
		t.Fatalf("ListenPacket 返回 %T，应为批量层", pc)
	}
	uc, err := n.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	if _, ok := uc.(*batchConn); !ok {
		t.Fatalf("ListenUDP 返回 %T，应为批量层", uc)
	}
	if _, err := uc.WriteToUDP([]byte("hi"), pc.LocalAddr().(*net.UDPAddr)); err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	if n, _, err := pc.ReadFrom(buf); err != nil || string(buf[:n]) != "hi" {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestWrapRecognizesFamilyFromBoundAddress(t *testing.T) {
	raw, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc := Wrap("udp", raw)
	defer pc.Close()
	if _, ok := pc.(*batchConn); !ok {
		t.Fatalf("network=udp、绑定具体 IPv4 地址应包批量层，实际 %T", pc)
	}
	wild, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer wild.Close()
	if got := Wrap("udp", wild); got != wild {
		t.Fatal("双栈通配 socket 不应包装")
	}
}

func TestBatchConnFallbackToSingleSyscalls(t *testing.T) {
	a, b := listenBatch(t), listenBatch(t)
	a.(*batchConn).noBatchWrite = true
	b.(*batchConn).noBatchRead = true
	for i := 0; i < 50; i++ {
		if _, err := a.WriteTo([]byte{byte(i), 9}, b.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	_ = b.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 8)
	for i := 0; i < 50; i++ {
		n, _, err := b.ReadFrom(buf)
		if err != nil || n != 2 || buf[0] != byte(i) {
			t.Fatalf("第 %d 个：n=%d err=%v buf=%v", i, n, err, buf[:n])
		}
	}
}
