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

// runServeUOT 在 net.Pipe 上起一条 v1 UoT 流（回显数据面），返回客户端一侧与 serveUOT 的返回值。
func runServeUOT(t *testing.T, version2 bool) (net.Conn, <-chan error) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	user := core.User{ID: 6601, UUID: "uot-serve"}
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
