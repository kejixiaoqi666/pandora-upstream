package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
)

// runServeUOT 在 net.Pipe 上起一条 UoT 流（回显数据面），返回客户端一侧与 serveUOT 的返回值。
func runServeUOT(t *testing.T, version2 bool) (net.Conn, <-chan error) {
	return runServeUOTFor(t, version2, core.User{ID: 6601, UUID: "uot-serve"})
}

// runServeUOTFor 同 runServeUOT，用户由调用方给（如带 SpeedLimit）。
func runServeUOTFor(t *testing.T, version2 bool, user core.User) (net.Conn, <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	var sessions userSessions
	sess := sessions.open(user, sessions.epoch(), server)
	done := make(chan error, 1)
	go func() {
		done <- serveUOT(context.Background(), server, version2, route.Meta{Protocol: "test", UserID: user.ID}, user, sess, uotStreamEnv{
			protocol: "test", plane: &hysteriaEchoPlane{}, limiters: &core.SpeedLimiters{}, report: func(error) {},
		})
	}()
	return client, done
}

func uotFrame(addr M.Socksaddr, payload []byte) []byte {
	var b bytes.Buffer
	_ = uot.AddrParser.WriteAddrPort(&b, addr)
	_ = binary.Write(&b, binary.BigEndian, uint16(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

func waitServeUOT(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("serveUOT 没有返回")
		return nil
	}
}

// 正常关流返回 nil；坏帧、截断带上分类交给观测链（改前一律返回 nil）；大于 16 KiB 的包照常转发（改前流悄悄结束）。
func TestServeUOTFrames(t *testing.T) {
	target := M.ParseSocksaddr("127.0.0.1:53")
	t.Run("大包回显后正常关流", func(t *testing.T) {
		client, done := runServeUOT(t, false)
		payload := bytes.Repeat([]byte{7}, 16385)
		go func() { _, _ = client.Write(uotFrame(target, payload)) }()
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := uot.AddrParser.ReadAddrPort(client); err != nil {
			t.Fatal(err)
		}
		var n uint16
		if err := binary.Read(client, binary.BigEndian, &n); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, n)
		if _, err := io.ReadFull(client, got); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("回显 %d 字节，err=%v", n, err)
		}
		_ = client.Close()
		if err := waitServeUOT(t, done); err != nil {
			t.Fatalf("正常关流应返回 nil：%v", err)
		}
	})
	for _, tc := range []struct {
		name  string
		bytes []byte
		want  string
	}{
		{"不认识的地址族", []byte{0x07, 1, 2, 3}, base.ConnErrProtocol},
		{"负载读到一半断开", uotFrame(target, make([]byte, 100))[:20], base.ConnErrTruncated},
		{"地址读到一半断开", uotFrame(target, nil)[:3], base.ConnErrTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, done := runServeUOT(t, false)
			go func() {
				_, _ = client.Write(tc.bytes)
				_ = client.Close()
			}()
			err := waitServeUOT(t, done)
			if err == nil {
				t.Fatalf("坏帧返回了 nil，期望分类 %q", tc.want)
			}
			if got := base.ClassifyConnError(err); got != tc.want {
				t.Fatalf("得到 %v（分类 %q），期望分类 %q", err, got, tc.want)
			}
		})
	}
}

// v2 请求头只等 uotRequestTimeout：停在半截请求头的连接按时关掉、上报超时（改前一直占着）。
func TestServeUOTRequestHeaderTimeout(t *testing.T) {
	old := uotRequestTimeout.Load()
	uotRequestTimeout.Store(int64(100 * time.Millisecond))
	t.Cleanup(func() { uotRequestTimeout.Store(old) })
	client, done := runServeUOT(t, true)
	start := time.Now()
	go func() { _, _ = client.Write([]byte{0}) }() // isConnect 之后就停住
	err := waitServeUOT(t, done)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("用了 %v 才关", elapsed)
	}
	if err == nil || base.ClassifyConnError(err) != base.ConnErrTimeout {
		t.Fatalf("得到 %v，期望超时", err)
	}
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("服务端应已关掉连接")
	}
}

// 上行卡在等用户限速令牌时，空闲期限照样收回整条流：关流的同时关 routed，取消等令牌、关掉上游
// （改前只关流，relayUOT 要等上行返回，上行一直等到令牌够，goroutine、上游 socket 与设备名额都留着）。
func TestServeUOTIdleWhileWaitingTokens(t *testing.T) {
	oldIdle, oldDev := uotIdleTimeout.Load(), uotDeviceIdleTimeout.Load()
	uotIdleTimeout.Store(int64(100 * time.Millisecond))
	uotDeviceIdleTimeout.Store(int64(100 * time.Millisecond))
	t.Cleanup(func() { uotIdleTimeout.Store(oldIdle); uotDeviceIdleTimeout.Store(oldDev) })
	// 1 kbps：桶容量 64 KiB（65536），每秒回填 125 字节。先发 65000 字节（一帧最长 65535），再发 1000 字节要等约 4 秒。
	user := core.User{ID: 6602, UUID: "uot-idle-tokens", SpeedLimit: 1}
	client, done := runServeUOTFor(t, false, user)
	go func() { _, _ = io.Copy(io.Discard, client) }()
	target := M.ParseSocksaddr("127.0.0.1:53")
	go func() {
		_, _ = client.Write(uotFrame(target, make([]byte, 65000)))
		_, _ = client.Write(uotFrame(target, make([]byte, 1000)))
	}()
	start := time.Now()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("空闲回收应返回 nil：%v", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("用了 %v 才收回", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等令牌时空闲期限到了，流没有收回")
	}
}

// Fless / Fraw 的 UDP 子流（relayStreamUOT）认 v2 的 connect 模式：请求头带固定目标，之后每帧只有长度与负载，
// 回包同样不带地址。sing 的 uot.Client.DialContext 走这个模式（如 sing-box 经出站发 DNS）；我们自己的
// flesswire、frawwire 客户端只发非 connect，所以这里直接驱动服务端。connect 模式没有目标的请求拒掉。
func TestRelayStreamUOTConnect(t *testing.T) {
	run := func(t *testing.T) (net.Conn, <-chan error) {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		user := core.User{ID: 6603, UUID: "uot-stream-connect"}
		var sessions userSessions
		sess := sessions.open(user, sessions.epoch(), server)
		done := make(chan error, 1)
		go func() {
			done <- relayStreamUOT(context.Background(), server, &hysteriaEchoPlane{}, route.Meta{Protocol: "fless", UserID: user.ID}, user, sess, nil, &core.SpeedLimiters{}, func(error) {})
		}()
		return client, done
	}
	t.Run("固定目标收发", func(t *testing.T) {
		client, done := run(t)
		target := M.ParseSocksaddr("127.0.0.1:53")
		pc, err := (&uot.Client{Version: uot.Version}).DialConn(client, true, target)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			payload := []byte{byte(i), 1, 2, 3}
			if _, err := pc.WriteTo(payload, target); err != nil {
				t.Fatal(err)
			}
			_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 64)
			n, _, err := pc.ReadFrom(buf)
			if err != nil || !bytes.Equal(buf[:n], payload) {
				t.Fatalf("第 %d 包回显 %x，err=%v", i, buf[:n], err)
			}
		}
		_ = pc.Close()
		if err := waitServeUOT(t, done); err != nil {
			t.Fatalf("正常关流应返回 nil：%v", err)
		}
	})
	t.Run("没有目标拒掉", func(t *testing.T) {
		client, done := run(t)
		go func() {
			_ = uot.WriteRequest(client, uot.Request{IsConnect: true, Destination: M.ParseSocksaddr("0.0.0.0:0")})
		}()
		if err := waitServeUOT(t, done); err == nil {
			t.Fatal("connect 模式没有目标应拒掉")
		}
	})
}

// 让出设备前的复查按 lastUp 现查：刚有上行就不算空闲，空闲满了才算。复查恒为真时，空闲判定与刷新 lastUp
// 之间来的上行挡不住让出（TestStreamDeviceReleaseIdleRechecks 只测设备一侧拿到 false 时不让）。
func TestUOTRelayStillIdle(t *testing.T) {
	var r uotRelay
	r.lastUp.Store(time.Now().UnixNano())
	if r.stillIdle(time.Minute) {
		t.Fatal("lastUp 刚刷新，不该算空闲")
	}
	r.lastUp.Store(time.Now().Add(-61 * time.Second).UnixNano())
	if !r.stillIdle(time.Minute) {
		t.Fatal("上行已空闲 61 秒，应算空闲满 1 分钟")
	}
}
