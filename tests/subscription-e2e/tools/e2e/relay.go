// 中转用例（夹具索引里带 sid_mark 的 <id>-relay-sid，由 node/service overlay 经真实的中转派生）：
// 中转在生产里是四层转发，Reality 握手在父节点的节点端上做。这里在节点前面起一个本地 TCP 转发当中转
// （走 QUIC 的 REALITY + XHTTP/H3 两个客户端都不支持，矩阵里没有，所以不转 UDP），
// 客户端拨转发端口；连之前核对订阅里的 short_id 带着凭据码（SID-NOT-MARKED），连通之后核对节点端
// 记下了这个码（kernel 的「Reality 专属 short_id」日志，SID-NOT-RECORDED）。
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// sidLogMsg 与 pdnd kernel/reality_sid_log.go 的日志消息一致。
const sidLogMsg = "Reality 专属 short_id"

// sidRecords 收节点端记下的专属 short_id：local（节点监听地址）→ short_id 列表。
var sidRecords = struct {
	sync.Mutex
	byLocal map[string][]string
}{byLocal: map[string][]string{}}

// sidCapture 在照常输出日志的同时收下 sidLogMsg 那几条。
type sidCapture struct{ slog.Handler }

func (h sidCapture) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == sidLogMsg {
		var local, sid string
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "local":
				local = a.Value.String()
			case "short_id":
				sid = a.Value.String()
			}
			return true
		})
		sidRecords.Lock()
		sidRecords.byLocal[local] = append(sidRecords.byLocal[local], sid)
		sidRecords.Unlock()
	}
	return h.Handler.Handle(ctx, r)
}

func (h sidCapture) WithAttrs(a []slog.Attr) slog.Handler { return sidCapture{h.Handler.WithAttrs(a)} }
func (h sidCapture) WithGroup(n string) slog.Handler      { return sidCapture{h.Handler.WithGroup(n)} }

func installSIDCapture() {
	slog.SetDefault(slog.New(sidCapture{slog.NewTextHandler(os.Stderr, nil)}))
}

// checkSIDMarked 核对订阅里这条线路的 short_id 是「原值 + 凭据码」。
func checkSIDMarked(sid, mark string) string {
	if len(sid) != 16 || !strings.HasSuffix(strings.ToLower(sid), mark) {
		return fmt.Sprintf("SID-NOT-MARKED 订阅里的 short_id=%q，应以凭据码 %s 结尾", sid, mark)
	}
	return ""
}

// checkSIDRecorded 核对节点端（监听 127.0.0.1:nodePort）记下了带这个凭据码的专属 short_id。
func checkSIDRecorded(nodePort int, mark string) string {
	local := fmt.Sprintf("127.0.0.1:%d", nodePort)
	sidRecords.Lock()
	defer sidRecords.Unlock()
	for _, sid := range sidRecords.byLocal[local] {
		if strings.HasSuffix(sid, mark) {
			return ""
		}
	}
	return fmt.Sprintf("SID-NOT-RECORDED 节点端 %s 没有记下凭据码 %s（记下的: %v）", local, mark, sidRecords.byLocal[local])
}

// startRelay 在 127.0.0.1 上起 TCP 转发到 target（节点端），返回端口。
func startRelay(target string) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	cleanup = append(cleanup, func() { ln.Close() })
	go relayTCP(ln, target)
	return ln.Addr().(*net.TCPAddr).Port
}

func relayTCP(ln net.Listener, target string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			u, err := net.DialTimeout("tcp", target, 5*time.Second)
			if err != nil {
				return
			}
			defer u.Close()
			go func() { io.Copy(u, c); u.(*net.TCPConn).CloseWrite() }()
			io.Copy(c, u)
		}()
	}
}
