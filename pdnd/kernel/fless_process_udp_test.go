package kernel

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

func verifyFlessProcessUDP(t *testing.T, ctx context.Context, settings map[string]any, dialer outbound.Dialer, revoke func()) int64 {
	t.Helper()
	target, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		var b [4096]byte
		for {
			n, source, err := target.ReadFrom(b[:])
			if err != nil {
				return
			}
			_, _ = target.WriteTo(b[:n], source)
		}
	}()
	defer func() { _ = target.Close(); <-finished }()
	options := make(map[string]any, len(settings))
	for k, v := range settings {
		options[k] = v
	}
	options["user_id"], options["password"] = 9902, "public-native-udp-fixture"
	client, err := outbound.New(outbound.Options{Type: "fless", Tag: "process-udp", Settings: options, Dialer: dialer})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	packet, err := client.ListenUDP(ctx, M.ParseSocksaddr(target.LocalAddr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	_ = packet.SetDeadline(time.Now().Add(5 * time.Second))
	var total int64
	for round := range 2 {
		if round > 0 {
			if err := client.(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for _, size := range []int{64, 1200, 3000} {
			payload := bytes.Repeat([]byte{byte(size), byte(round)}, size/2)
			if _, err := packet.WriteTo(payload, target.LocalAddr()); err != nil {
				t.Fatal(err)
			}
			var got [4096]byte
			n, source, err := packet.ReadFrom(got[:])
			if err != nil || !bytes.Equal(got[:n], payload) || source.String() != target.LocalAddr().String() {
				t.Fatalf("双进程UDP=%d/%v", n, err)
			}
			total += int64(size)
		}
	}
	revoke()
	_ = packet.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := packet.ReadFrom(make([]byte, 4096)); err == nil {
		t.Fatal("owner撤销用户后双进程UDP仍可读取")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("owner撤销用户只等到读取超时，没有主动断线")
	}
	if p, err := client.ListenUDP(ctx, M.ParseSocksaddr(target.LocalAddr().String())); err == nil {
		_ = p.Close()
		t.Fatal("owner撤销后旧凭据仍可新建关联")
	}
	return total
}
