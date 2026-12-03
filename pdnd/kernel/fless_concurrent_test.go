package kernel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// 每个客户端持有独立AnyTLS池，使同一用户实际占满16个逻辑owner会话，而不是只开16条子流。
func verifyFlessConcurrentEndpoints(t *testing.T, ctx context.Context, adapter *flessAdapter, settings map[string]any, dialer outbound.Dialer) {
	t.Helper()
	const userID int64 = 9902
	const count = 16
	if err := adapter.AddUsers([]core.User{{ID: userID, UUID: "public-concurrent-fless-fixture"}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = adapter.DelUsers([]string{"public-concurrent-fless-fixture"}) }()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	var serving sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			serving.Add(1)
			go func() {
				defer serving.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				if _, err := io.Copy(conn, conn); err == nil {
					_ = conn.(*net.TCPConn).CloseWrite()
				}
			}()
		}
	}()
	defer func() { _ = target.Close(); <-acceptDone; serving.Wait() }()
	clients := make([]outbound.Outbound, count)
	conns := make([]net.Conn, count)
	defer func() {
		for i, client := range clients {
			if conns[i] != nil {
				_ = conns[i].Close()
			}
			if client != nil {
				_ = client.Close()
			}
		}
	}()
	ready := make(chan error, count)
	for i := range count {
		options := make(map[string]any, len(settings))
		for k, v := range settings {
			options[k] = v
		}
		options["user_id"], options["password"] = userID, "public-concurrent-fless-fixture"
		clients[i], err = outbound.New(outbound.Options{Type: "fless", Tag: "concurrent", Settings: options, Dialer: dialer})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range count {
		go func() {
			var err error
			conns[i], err = clients[i].DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
			if err == nil {
				_ = conns[i].SetDeadline(time.Now().Add(10 * time.Second))
			}
			ready <- err
		}()
	}
	var firstErr error
	for range count {
		if err := <-ready; err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		t.Fatalf("并发建连：%v", firstErr)
	}
	adapter.sessions.mu.Lock()
	live := len(adapter.sessions.conns[userID])
	adapter.sessions.mu.Unlock()
	if live != count || len(adapter.OnlineIPs()[userID]) != 1 {
		t.Fatalf("并发会话/设备=%d/%d", live, len(adapter.OnlineIPs()[userID]))
	}
	overflowSettings := make(map[string]any, len(settings))
	for k, v := range settings {
		overflowSettings[k] = v
	}
	overflowSettings["user_id"], overflowSettings["password"] = userID, "public-concurrent-fless-fixture"
	overflow, err := outbound.New(outbound.Options{Type: "fless", Tag: "overflow", Settings: overflowSettings, Dialer: dialer})
	if err != nil {
		t.Fatal(err)
	}
	overflowConn, overflowErr := overflow.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
	if overflowConn != nil {
		_ = overflowConn.Close()
	}
	_ = overflow.Close()
	if overflowErr == nil || ctx.Err() != nil {
		t.Fatalf("第17个逻辑会话未及时按限额拒绝：%v", overflowErr)
	}
	for i := range count {
		go func() {
			ready <- func() error {
				payload := bytes.Repeat([]byte(fmt.Sprintf("stream-%02d/", i)), 4096)
				for round := range 2 {
					if round == 1 {
						if err := clients[i].(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
							return fmt.Errorf("第%d条迁移：%w", i, err)
						}
					}
					if _, err := conns[i].Write(payload); err != nil {
						return fmt.Errorf("第%d条第%d轮写：%w", i, round, err)
					}
					got := make([]byte, len(payload))
					if _, err := io.ReadFull(conns[i], got); err != nil {
						return fmt.Errorf("第%d条第%d轮读：%w", i, round, err)
					}
					if !bytes.Equal(got, payload) {
						return fmt.Errorf("第%d条迁移数据不一致", i)
					}
				}
				if err := conns[i].(interface{ CloseWrite() error }).CloseWrite(); err != nil {
					return fmt.Errorf("第%d条半关闭：%w", i, err)
				}
				if _, err := io.Copy(io.Discard, conns[i]); err != nil {
					return fmt.Errorf("第%d条收尾读：%w", i, err)
				}
				// 双向 FIN 后服务端会发子流 FIN，先到时本地 Close 返回 net.ErrClosed，属正常收尾。
				if err := conns[i].Close(); err != nil && !errors.Is(err, net.ErrClosed) {
					return fmt.Errorf("第%d条关闭：%w", i, err)
				}
				return nil
			}()
		}()
	}
	for range count {
		if err := <-ready; err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if accepted.Load() != count {
		t.Fatalf("迁移目标连接数=%d，期望%d", accepted.Load(), count)
	}
	traffic, err := adapter.SnapshotTraffic()
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range traffic {
		if value.ID == userID && value.Upload == int64(count*2*4096*len("stream-00/")) && value.Download == value.Upload {
			return
		}
	}
	t.Fatal("16并发迁移后的用户应用字节计量不一致")
}
