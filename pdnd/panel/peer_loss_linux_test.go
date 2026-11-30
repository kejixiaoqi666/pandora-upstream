//go:build linux

package panel

import (
	"net"
	"testing"
	"time"
)

// 真内核里的 netlink：自己起一条回环 TCP 连接，确认采样器能读到已建立连接且不报错。
// 回环地址的前缀为空，所以这里只验证读数路径与计数字段，不验证网段聚合。
func TestCollectPeerSamplesSeesLoopbackConn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("本机不能监听：", err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			buf := make([]byte, 4096)
			for {
				if _, err := c.Read(buf); err != nil {
					return
				}
			}
		}
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(make([]byte, 2048)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	samples, err := collectPeerSamples()
	if err != nil {
		t.Skip("netlink 不可用（容器或被禁）：", err)
	}
	var withBytes int
	for _, s := range samples {
		if s.C.BytesSent >= 2048 {
			withBytes++
		}
	}
	if withBytes == 0 {
		t.Fatalf("应读到至少一条发送了 2048 字节的连接，共 %d 条已建立连接", len(samples))
	}
}
