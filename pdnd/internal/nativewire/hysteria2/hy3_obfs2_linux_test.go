//go:build linux

package hysteria2

import (
	"bytes"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"golang.org/x/net/ipv4"
)

// 混淆层发包不比裸 socket 多分配：随机数缓冲曾放在栈上、经接口 seal 传出后逃逸，
// 每包多一次 2KB 堆分配，闸门测出开混淆时每条空闲连接 RSS +15%（11-14）。
func TestBatchObfsWriteAllocsMatchRawSocket(t *testing.T) {
	a, b := udpPair(t)
	to := b.LocalAddr().(*net.UDPAddr)
	payload := bytes.Repeat([]byte{7}, 1200)
	raw := testing.AllocsPerRun(200, func() { _, _, _ = a.WriteMsgUDP(payload, nil, to) })
	obfs2, err := newObfs2Obfs("obfs2-alloc")
	if err != nil {
		t.Fatal(err)
	}
	for name, conn := range map[string]*batchObfsConn{
		"salamander": newServerSalamanderConn(a, []byte("obfs-secret")).(*batchObfsConn),
		"obfs2":      newServerObfs2Conn(a, obfs2).(*batchObfsConn),
	} {
		got := testing.AllocsPerRun(200, func() { _, _, _ = conn.WriteMsgUDP(payload, nil, to) })
		if got > raw {
			t.Errorf("%s 每包分配 %.1f 次，裸 socket %.1f 次", name, got, raw)
		}
	}
}

// 批量 obfs2 按 GSO 发出的一串段，对端用逐包实现逐个解出，内容与段边界不变；
// 单包会补长，GSO 段不补长。
func TestBatchObfs2GSOWriteDecodesPerPacket(t *testing.T) {
	a, b := udpPair(t)
	obfs, err := newObfs2Obfs("obfs2-batch")
	if err != nil {
		t.Fatal(err)
	}
	sender := newServerObfs2Conn(a, obfs).(*batchObfsConn)
	receiver := hy3wire.NewObfs2Conn(b, obfs.codec, nil)
	segments := [][]byte{bytes.Repeat([]byte{1}, 1200), bytes.Repeat([]byte{2}, 1200), bytes.Repeat([]byte{3}, 400)}
	joined := bytes.Join(segments, nil)
	if n, _, err := sender.WriteMsgUDP(joined, segmentOOB(1200), b.LocalAddr().(*net.UDPAddr)); err != nil || n != len(joined) {
		t.Fatalf("WriteMsgUDP n=%d err=%v", n, err)
	}
	buffer := make([]byte, 2048)
	for i, want := range segments {
		_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
		k, _, err := receiver.ReadFrom(buffer)
		if err != nil || !bytes.Equal(buffer[:k], want) {
			t.Fatalf("第 %d 段 k=%d err=%v", i, k, err)
		}
	}
	if _, err := sender.WriteTo([]byte("single"), b.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
	if k, _, err := receiver.ReadFrom(buffer); err != nil || string(buffer[:k]) != "single" {
		t.Fatalf("单包 %q err=%v", buffer[:k], err)
	}
}

// ReadBatch：合法包原地解出，随机包与重放的握手包长度置 0（quic-go 当空包丢）。
func TestBatchObfs2ReadBatchDropsGarbageAndReplay(t *testing.T) {
	a, b := udpPair(t)
	obfs, err := newObfs2Obfs("obfs2-batch")
	if err != nil {
		t.Fatal(err)
	}
	receiver := newServerObfs2Conn(a, obfs).(*batchObfsConn)
	sender := hy3wire.NewObfs2Conn(b, obfs.codec, nil)
	shortHeader := append([]byte{0x40}, bytes.Repeat([]byte{7}, 99)...)
	longHeader := append([]byte{0xC0}, bytes.Repeat([]byte{8}, 1199)...)
	junk := make([]byte, 1250)
	_, _ = rand.Read(junk)
	// 先发一个握手包，记下它的密文好重放。
	sniff, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sniff.Close()
	if _, err := hy3wire.NewObfs2Conn(b, obfs.codec, nil).WriteTo(longHeader, sniff.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	captured := make([]byte, 2048)
	_ = sniff.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := sniff.ReadFrom(captured)
	if err != nil {
		t.Fatal(err)
	}
	captured = captured[:n]
	raw := b
	for _, send := range []func() error{
		func() error { _, err := sender.WriteTo(shortHeader, a.LocalAddr()); return err },
		func() error { _, err := raw.WriteTo(junk, a.LocalAddr()); return err },
		func() error { _, err := raw.WriteTo(captured, a.LocalAddr()); return err },
		func() error { _, err := raw.WriteTo(captured, a.LocalAddr()); return err },
	} {
		if err := send(); err != nil {
			t.Fatal(err)
		}
	}
	ms := make([]ipv4.Message, 8)
	for i := range ms {
		ms[i].Buffers = [][]byte{make([]byte, 1452)}
	}
	var lengths []int
	_ = a.SetReadDeadline(time.Now().Add(2 * time.Second))
	for len(lengths) < 4 {
		k, err := receiver.ReadBatch(ms, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms[:k] {
			lengths = append(lengths, m.N)
		}
	}
	// 短包头、随机包、第一次握手包、重放的握手包。
	if lengths[0] != len(shortHeader) || lengths[1] != 0 || lengths[2] != len(longHeader) || lengths[3] != 0 {
		t.Fatalf("lengths=%v", lengths)
	}
}
