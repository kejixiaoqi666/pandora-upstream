package flesswire

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestAsymmetricClientAuthenticatedMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	claims := fixtureDirectionClaims()
	var starts, upDials, downDials atomic.Int32
	server, err := NewAsymmetricServer(ctx, AsymmetricServerOptions{Scope: claims.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
		Handle: func(_ context.Context, _ int64, conn net.Conn) {
			starts.Add(1)
			_, _ = io.Copy(conn, conn)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _ = server.ServePath(ctx, conn) }()
		}
	}()
	client, err := DialAsymmetric(ctx, ctx, AsymmetricClientOptions{Scope: claims.Scope, UserID: claims.UserID, Password: "public-direction-fixture",
		Dial: func(ctx context.Context, direction byte) (net.Conn, error) {
			if direction == DirectionUp {
				upDials.Add(1)
			} else {
				downDials.Add(1)
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	canceled, stop := context.WithCancel(ctx)
	stop()
	if err := client.MigrateDownlink(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的迁移请求=%v", err)
	}
	if client.ctx.Err() != nil || downDials.Load() != 1 {
		t.Fatal("已取消迁移破坏了原会话或发起了新拨号")
	}
	for sequence := range 4 {
		var sent, got [4096]byte
		binary.BigEndian.PutUint64(sent[:], uint64(sequence))
		if _, err := client.Write(sent[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(client, got[:]); err != nil || sent != got {
			t.Fatalf("第%d次回声失败：%v", sequence, err)
		}
		if sequence < 3 {
			if err := client.MigrateDownlink(ctx); err != nil {
				t.Fatalf("第%d次迁移失败：%v", sequence, err)
			}
		}
	}
	// 同时提交迁移，必须串行完成严格递增的代次，不能重建内层处理者。
	migrationDone := make(chan error, 8)
	for range 8 {
		go func() { migrationDone <- client.MigrateDownlink(ctx) }()
	}
	for range 8 {
		if err := <-migrationDone; err != nil {
			t.Fatal("并发迁移失败：", err)
		}
	}
	if _, err := client.Write([]byte("after-migration")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("after-migration"))
	if _, err := io.ReadFull(client, got); err != nil || string(got) != "after-migration" {
		t.Fatalf("并发迁移后的数据=%q，错误=%v", got, err)
	}
	if starts.Load() != 1 || upDials.Load() != 1 || downDials.Load() != 12 {
		t.Fatalf("启动/上行/下行=%d/%d/%d", starts.Load(), upDials.Load(), downDials.Load())
	}
	server.Revoke(claims.UserID)
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("撤销后仍可读取")
	}
}
