package kernel

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestHysteria2ClosedStartReleasesHop(t *testing.T) {
	cert, key := testXHTTPServerCertFiles(t)
	main, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	extra, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		_ = main.Close()
		t.Fatal(err)
	}
	port := main.LocalAddr().(*net.UDPAddr).Port
	hop := extra.LocalAddr().(*net.UDPAddr).Port
	_ = main.Close()
	_ = extra.Close()
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"cert_path": cert, "key_path": key, "hop_ports": strconv.Itoa(hop)}}}
	a, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	if err := a.Start(context.Background(), spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err == nil {
		t.Fatal("关闭后启动应失败")
	}
	for _, p := range []int{port, hop} {
		pc, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err != nil {
			t.Fatalf("关闭后启动泄漏端口 %d: %v", p, err)
		}
		_ = pc.Close()
	}
}

func TestHysteria2HopReadDeadlineChangesAndClose(t *testing.T) {
	for _, action := range []string{"extend", "clear", "close"} {
		t.Run(action, func(t *testing.T) {
			pc, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			c := newHysteria2HopPacketConn(pc, nil)
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			result := make(chan error, 2)
			for range 2 {
				go func() { _, _, err := c.ReadFrom(make([]byte, 8)); result <- err }()
			}
			switch action {
			case "extend":
				_ = c.SetReadDeadline(time.Now().Add(time.Hour))
			case "clear":
				_ = c.SetReadDeadline(time.Time{})
			case "close":
				_ = c.Close()
			}
			if action != "close" {
				select {
				case err := <-result:
					t.Fatalf("旧截止不应结束读取: %v", err)
				case <-time.After(150 * time.Millisecond):
				}
				_ = c.Close()
			}
			for range 2 {
				select {
				case err := <-result:
					if !errors.Is(err, net.ErrClosed) {
						t.Fatalf("关闭应唤醒全部读取者: %v", err)
					}
				case <-time.After(time.Second):
					t.Fatal("关闭未唤醒读取者")
				}
			}
		})
	}
}

func TestHysteria2HopReadDeadlineWakesWaiter(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := newHysteria2HopPacketConn(pc, nil)
	defer c.Close()
	result := make(chan error, 1)
	go func() { _, _, err := c.ReadFrom(make([]byte, 8)); result <- err }()
	if err := c.SetReadDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("读取应超时: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("deadline 没有唤醒 channel 读取者")
	}
	// 清除截止后接收仍可恢复，不因底层读循环退出而永久失效。
	_ = c.SetReadDeadline(time.Time{})
	client, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.WriteTo([]byte("ok"), c.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	b := make([]byte, 8)
	n, _, err := c.ReadFrom(b)
	if err != nil || string(b[:n]) != "ok" {
		t.Fatalf("清除截止后读取: %q %v", b[:n], err)
	}
}
