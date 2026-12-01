package outbound

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	M "github.com/sagernet/sing/common/metadata"
)

// DialTCPPublic 给节点自己发起的连接（出站组的检查）用：口径同 core.DialPublic，allow_private_destinations 放开时也
// 不连回环、内网，域名按解析出的 IP 拦（防 DNS 指向内网）。本机网卡地址与本地路由的预检由 core 的用例钉住
// （TestPublicDialControlRejectsLocalInterfaceAddrs 等），这里钉住 direct 确实走那条路。
func TestDirectDialTCPPublic(t *testing.T) {
	allowPrivate(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
			_ = c.Close()
		}
	}()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	d := NewDirect("direct", "", stubResolver{"evil.test": {netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.0.0.1")}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for _, dest := range []M.Socksaddr{M.ParseSocksaddrHostPort("127.0.0.1", port), M.ParseSocksaddrHostPort("evil.test", port)} {
		if c, err := d.DialTCPPublic(ctx, dest); err == nil || !errors.Is(err, core.ErrNonPublicTarget) {
			if c != nil {
				_ = c.Close()
			}
			t.Fatalf("%s：开关放开时检查也不该连私网，得 %v", dest, err)
		}
	}
	// 对照：开关确实放开了，用户目标的拨号能连到同一个地址
	c, err := d.DialTCP(ctx, M.ParseSocksaddrHostPort("evil.test", port))
	if err != nil {
		t.Fatalf("对照：放开后用户目标应能连回环：%v", err)
	}
	_ = c.Close()
}

// 绑了源 IP 的 direct 走 DialTCPPublic 时源 IP 照旧：从回环上的 127.0.0.2 连公网地址连不出去，报错里带着这个源地址。
func TestDirectDialTCPPublicKeepsSendThrough(t *testing.T) {
	d := boundDirect(t, "127.0.0.2")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := d.DialTCPPublic(ctx, M.ParseSocksaddrHostPort("203.0.113.1", 80))
	if err == nil {
		_ = c.Close()
		t.Fatal("从回环源地址连公网地址不该成功")
	}
	if !strings.Contains(err.Error(), "127.0.0.2") {
		t.Fatalf("拨号没有绑源 IP：%v", err)
	}
}
