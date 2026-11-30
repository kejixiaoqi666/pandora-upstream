package hy3wire

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

// tlsLoopbackPair 起一对经 TLS 1.3 的回环连接：server 端交给 TCPPacketMux，client 端模拟 HY3 客户端。
func tlsLoopbackPair(tb testing.TB) (server, client net.Conn) {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"example.test"}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		tb.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			accepted <- nil
			return
		}
		sc := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
		if sc.Handshake() != nil {
			accepted <- nil
			return
		}
		accepted <- sc
	}()
	cc, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	if err != nil {
		tb.Fatal(err)
	}
	server = <-accepted
	if server == nil {
		tb.Fatal("服务端握手失败")
	}
	tb.Cleanup(func() { _ = server.Close(); _ = cc.Close() })
	return server, cc
}

// 服务端 WriteTo 并发发出的每个包，客户端都按帧收齐，且同一写者的包保持顺序。
func TestTCPPacketMuxWriteToDeliversAllInOrder(t *testing.T) {
	server, client := tlsLoopbackPair(t)
	mux := NewTCPPacketMux(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	t.Cleanup(func() { _ = mux.Close() })
	go mux.Serve(server, bufio.NewReader(server))
	// Serve 登记连接要一点时间。
	deadline := time.Now().Add(2 * time.Second)
	for {
		mux.mu.Lock()
		n := len(mux.conns)
		mux.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("连接没登记")
		}
		time.Sleep(time.Millisecond)
	}
	const writers, perWriter = 4, 500
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				p := make([]byte, 1200)
				p[0], p[1] = byte(w), 0
				binary.BigEndian.PutUint16(p[2:], uint16(i))
				if _, err := mux.WriteTo(p, client.LocalAddr()); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	reader := bufio.NewReader(client)
	next := make([]int, writers)
	buf := make([]byte, TCPFrameMax)
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	for got := 0; got < writers*perWriter; got++ {
		n, err := readFrame(reader, buf)
		if err != nil || n != 1200 {
			t.Fatalf("第 %d 帧 n=%d err=%v", got, n, err)
		}
		w, seq := int(buf[0]), int(binary.BigEndian.Uint16(buf[2:]))
		if seq != next[w] {
			t.Fatalf("写者 %d 乱序：要 %d 收到 %d", w, next[w], seq)
		}
		next[w]++
	}
	wg.Wait()
}

// 客户端 StreamPacketConn 写出的包，服务端汇聚连接按帧收齐。
func TestStreamPacketConnWriteToDelivers(t *testing.T) {
	server, client := tlsLoopbackPair(t)
	mux := NewTCPPacketMux(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	t.Cleanup(func() { _ = mux.Close() })
	go mux.Serve(server, bufio.NewReader(server))
	sc := NewStreamPacketConn(client)
	const total = 2000
	go func() {
		for i := 0; i < total; i++ {
			p := make([]byte, 900)
			binary.BigEndian.PutUint16(p, uint16(i))
			if _, err := sc.WriteTo(p, nil); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, TCPFrameMax)
	for i := 0; i < total; i++ {
		n, _, err := mux.ReadFrom(buf)
		if err != nil || n != 900 || int(binary.BigEndian.Uint16(buf)) != i {
			t.Fatalf("第 %d 个包 n=%d err=%v 序号=%d", i, n, err, binary.BigEndian.Uint16(buf))
		}
	}
	_ = sc.Close()
}

// 对端断开后，WriteTo 不再阻塞也不泄漏写协程。
func TestTCPPacketMuxWriteAfterPeerCloseDoesNotBlock(t *testing.T) {
	server, client := tlsLoopbackPair(t)
	mux := NewTCPPacketMux(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	t.Cleanup(func() { _ = mux.Close() })
	go mux.Serve(server, bufio.NewReader(server))
	time.Sleep(50 * time.Millisecond)
	_ = client.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := make([]byte, 1200)
		for i := 0; i < 5000; i++ {
			_, _ = mux.WriteTo(p, client.LocalAddr())
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("对端断开后 WriteTo 卡住")
	}
}

func BenchmarkTCPPacketMuxWriteTo(b *testing.B) {
	server, client := tlsLoopbackPair(b)
	mux := NewTCPPacketMux(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	b.Cleanup(func() { _ = mux.Close() })
	go mux.Serve(server, bufio.NewReader(server))
	time.Sleep(50 * time.Millisecond)
	recv := make(chan struct{})
	go func() {
		reader := bufio.NewReaderSize(client, 64<<10)
		buf := make([]byte, TCPFrameMax)
		for i := 0; i < b.N; i++ {
			if _, err := readFrame(reader, buf); err != nil {
				break
			}
		}
		close(recv)
	}()
	p := make([]byte, 1200)
	b.SetBytes(1200)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = mux.WriteTo(p, client.LocalAddr())
	}
	<-recv
}

// 收到的帧不续空闲期限：只发空帧、或只发服务端不回的垃圾帧的连接到点被关；服务端回包才续期。
func TestTCPPacketMuxEmptyFramesDoNotExtendIdle(t *testing.T) {
	cases := []struct {
		name    string
		payload int
		reply   bool // 服务端（QUIC）是否往这条连接回包
		open    bool
	}{
		{"只发空帧", 0, false, false},
		{"只发服务端不回的垃圾帧", 1, false, false},
		{"服务端回包", 1, true, true},
	}
	for _, tc := range cases {
		server, client := tlsLoopbackPair(t)
		mux := NewTCPPacketMux(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		mux.idle = 300 * time.Millisecond
		t.Cleanup(func() { _ = mux.Close() })
		go mux.Serve(server, bufio.NewReader(server))
		stop := make(chan struct{})
		go func() {
			frame := binary.BigEndian.AppendUint16(nil, uint16(tc.payload))
			frame = append(frame, make([]byte, tc.payload)...)
			for {
				select {
				case <-stop:
					return
				case <-time.After(50 * time.Millisecond):
				}
				if _, err := client.Write(frame); err != nil {
					return
				}
				if tc.reply {
					_, _ = mux.WriteTo([]byte{1}, server.RemoteAddr())
				}
			}
		}()
		var err error
		deadline := time.Now().Add(900 * time.Millisecond)
		_ = client.SetReadDeadline(deadline)
		for err == nil {
			_, err = client.Read(make([]byte, 64))
		}
		close(stop)
		ne, timeout := err.(net.Error)
		closed := !(timeout && ne.Timeout())
		if closed == tc.open {
			t.Fatalf("%s：连接被关=%v，应为 %v（%v）", tc.name, closed, !tc.open, err)
		}
		_ = client.Close()
	}
}
