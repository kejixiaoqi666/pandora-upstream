package db_test

// 要库，本机没有 PG 时跳过，以 CI 为准。

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/db"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"go.uber.org/zap"
)

// 真实 pgx + GORM 在请求取消、到期时返回的错误：取消要被 errs.IsCanceled 认出来（SQL 日志降级才起作用），
// 到期与独立故障不能被当成取消。手写的 %w 包装只能证明判定函数，这里证明驱动真的给出这样的错误链。
func TestRealDriverCancellationClassification(t *testing.T) {
	d := testkit.DB(t)
	var one int
	// 预热连接，免得取消落在建连上而不是查询执行中
	if err := d.Conn(context.Background()).Raw("SELECT 1").Scan(&one).Error; err != nil {
		t.Fatalf("预热: %v", err)
	}

	t.Run("查询执行中被取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(100*time.Millisecond, cancel)
		start := time.Now()
		err := d.Conn(ctx).Exec("SELECT pg_sleep(5)").Error
		if err == nil {
			t.Fatal("取消后查询应返回错误")
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("取消后 %v 才返回，查询没被打断", elapsed)
		}
		t.Logf("错误形状 %T: %v", err, err)
		if !errs.IsCanceled(ctx, err) {
			t.Fatalf("真实驱动的取消错误没被 errs.IsCanceled 认出: %T %v", err, err)
		}
	})

	t.Run("发起查询前已取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := d.Conn(ctx).Exec("SELECT 1").Error
		if err == nil {
			t.Fatal("已取消的 ctx 上查询应返回错误")
		}
		t.Logf("错误形状 %T: %v", err, err)
		if !errs.IsCanceled(ctx, err) {
			t.Fatalf("真实驱动的取消错误没被 errs.IsCanceled 认出: %T %v", err, err)
		}
	})

	t.Run("到期不是取消", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		err := d.Conn(ctx).Exec("SELECT pg_sleep(5)").Error
		if err == nil {
			t.Fatal("到期后查询应返回错误")
		}
		t.Logf("错误形状 %T: %v", err, err)
		if errs.IsCanceled(ctx, err) {
			t.Fatalf("到期被当成了取消: %T %v", err, err)
		}
	})

	t.Run("独立 SQL 故障随后请求也取消了仍不是取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		err := d.Conn(ctx).Exec("SELECT * FROM pandora_no_such_table").Error
		cancel()
		if err == nil {
			t.Fatal("查不存在的表应返回错误")
		}
		t.Logf("错误形状 %T: %v", err, err)
		if errs.IsCanceled(ctx, err) {
			t.Fatalf("独立故障被当成了取消: %T %v", err, err)
		}
	})
}

// stallProxy 是回环上的 TCP 转发：服务端到客户端一直转发；stall 置位后不再读客户端发来的字节，
// 客户端的写缓冲写满后写操作就会阻塞，用来复现「取消落在写阶段」。
type stallProxy struct {
	addr  string
	stall atomic.Bool
}

func newStallProxy(t *testing.T, upstream string) *stallProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	p := &stallProxy{addr: ln.Addr().String()}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = up.Close() })
			go func() { _, _ = io.Copy(c, up) }()
			go func() {
				buf := make([]byte, 32*1024)
				for {
					if p.stall.Load() {
						time.Sleep(10 * time.Millisecond)
						continue
					}
					_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
					n, err := c.Read(buf)
					if n > 0 {
						if _, werr := up.Write(buf[:n]); werr != nil {
							return
						}
					}
					var ne net.Error
					if err != nil && (!errors.As(err, &ne) || !ne.Timeout()) {
						return
					}
				}
			}()
		}
	}()
	return p
}

// 取消落在写阶段：pgx 的上下文监视器把连接期限设成过去来打断阻塞的写，错误是 writeError 包着的 i/o timeout，
// pgconn 在这条路径上没把它换成 context.Canceled。真实线上每几分钟出现两条，判定要认出来；
// 同样形状但请求没取消（到期、独立网络超时）不能算取消。
func TestRealDriverCancelDuringWrite(t *testing.T) {
	base := testkit.DB(t)
	var name string
	if err := base.Conn(context.Background()).Raw("SELECT current_database()").Scan(&name).Error; err != nil {
		t.Fatalf("取库名: %v", err)
	}
	u, err := url.Parse(os.Getenv(testkit.DSNEnv))
	if err != nil {
		t.Fatalf("解析 DSN: %v", err)
	}
	proxy := newStallProxy(t, u.Host)
	u.Host = proxy.addr
	u.Path = "/" + name
	d, err := db.Open(context.Background(), db.Options{URL: u.String(), MaxConns: 1, Logger: zap.NewNop()})
	if err != nil {
		t.Fatalf("经代理打开: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	var one int
	if err := d.Conn(context.Background()).Raw("SELECT 1").Scan(&one).Error; err != nil {
		t.Fatalf("预热: %v", err)
	}
	big := strings.Repeat("x", 64<<20) // 远大于回环的套接字缓冲，写必然阻塞

	run := func(ctx context.Context) error {
		// 上一轮出错的连接会被丢弃，先放行并重建，再让代理卡住写
		proxy.stall.Store(false)
		if err := d.Conn(context.Background()).Raw("SELECT 1").Scan(&one).Error; err != nil {
			t.Fatalf("预热: %v", err)
		}
		proxy.stall.Store(true)
		defer proxy.stall.Store(false)
		var n int
		return d.Conn(ctx).Raw("SELECT length(?::text)", big).Scan(&n).Error
	}

	t.Run("写阻塞时被取消", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(300*time.Millisecond, cancel)
		err := run(ctx)
		if err == nil {
			t.Fatal("取消后应返回错误")
		}
		t.Logf("错误形状 %T: %v", err, err)
		if errors.Is(err, context.Canceled) {
			t.Skip("驱动已把写阶段的取消换成 context.Canceled，不再需要额外判定")
		}
		if !errs.IsCanceled(ctx, err) {
			t.Fatalf("写阶段的取消没被认出: %T %v", err, err)
		}
	})

	t.Run("写阻塞时到期不是取消", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		err := run(ctx)
		if err == nil {
			t.Fatal("到期后应返回错误")
		}
		t.Logf("错误形状 %T: %v", err, err)
		if errs.IsCanceled(ctx, err) {
			t.Fatalf("到期被当成了取消: %T %v", err, err)
		}
	})
}
