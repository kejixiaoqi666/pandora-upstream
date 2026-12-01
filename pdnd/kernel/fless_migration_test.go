package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// 在真实REALITY/AnyTLS/NativeCore链路里迁移正在下载的TCP，不只测空闲UDP关联。
func verifyFlessTCPMigration(t *testing.T, ctx context.Context, client outbound.Outbound) {
	t.Helper()
	for _, continuous := range []bool{false, true} {
		verifyFlessTCPMigrationMode(t, ctx, client, continuous)
	}
}

func verifyFlessTCPMigrationMode(t *testing.T, ctx context.Context, client outbound.Outbound, continuous bool) {
	t.Helper()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	payload := make([]byte, 2<<20)
	for offset := 0; offset < len(payload); offset += 8 {
		binary.BigEndian.PutUint64(payload[offset:], uint64(offset))
	}
	var accepts atomic.Int32
	var workers sync.WaitGroup
	resume := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(resume) })
	done := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		conn, err := target.Accept()
		if err != nil {
			done <- err
			return
		}
		accepts.Add(1)
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
		var request [7]byte
		if _, err = io.ReadFull(conn, request[:]); err == nil && string(request[:]) != "request" {
			err = io.ErrUnexpectedEOF
		}
		if err == nil {
			_, err = conn.Write(payload[:65536])
		}
		if err == nil && !continuous {
			select {
			case <-resume:
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		if err == nil {
			_, err = conn.Write(payload[65536:])
		}
		if err == nil {
			err = conn.(*net.TCPConn).CloseWrite()
		}
		if err == nil {
			_, err = io.Copy(io.Discard, conn)
		}
		done <- err
	}()
	defer func() { release.Do(func() { close(resume) }); _ = target.Close(); workers.Wait() }()
	conn, err := client.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := io.WriteString(conn, "request"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got[:65536]); err != nil {
		t.Fatal(err)
	}
	if continuous {
		readDone := make(chan error, 1)
		go func() {
			_, err := io.ReadFull(conn, got[65536:])
			readDone <- err
		}()
		for range 4 {
			if err := client.(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
				_ = conn.Close()
				t.Fatalf("连续下载迁移失败：%v（读端：%v）", err, <-readDone)
			}
		}
		if err := <-readDone; err != nil {
			t.Fatal(err)
		}
	} else {
		if err := client.(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
			t.Fatal(err)
		}
		release.Do(func() { close(resume) })
		if _, err := io.ReadFull(conn, got[65536:]); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("迁移后的下载字节丢失、重复或乱序")
	}
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if accepts.Load() != 1 {
		t.Fatal("迁移重建了TCP目标")
	}
	// 若错误地重拨第二条目标连接，不能仅凭第一次Accept计数漏掉它。
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(30 * time.Millisecond))
	unexpected, err := target.Accept()
	if err == nil {
		_ = unexpected.Close()
		t.Fatal("迁移创建了额外目标连接")
	}
	if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatal("无法核对额外目标连接：", err)
	}
}
