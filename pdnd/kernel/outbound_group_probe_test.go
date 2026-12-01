package kernel

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 检查是节点按面板配置自己发起的：direct 成员（含内建 direct）按 core.DialPublic 的口径拨，代理成员把检查地址原样交给代理
// （探的是代理那一侧，设计之内）。明摆着指向本机的主机名与非公网 IP 字面量在 parseProbeURL 就拒了（TestBuildRejectsBadGroups）。

// tunnelProxy 是真正转发的 HTTP CONNECT 代理：按请求里的目标拨过去再双向拷贝。
type tunnelProxy struct {
	addr    string
	connect atomic.Int64
}

func newTunnelProxy(t *testing.T) *tunnelProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &tunnelProxy{addr: ln.Addr().String()}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *tunnelProxy) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	up, err := net.DialTimeout("tcp", req.Host, time.Second)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer up.Close()
	p.connect.Add(1)
	_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() { _, _ = io.Copy(up, br) }()
	_, _ = io.Copy(c, up)
}

func (p *tunnelProxy) outbound(tag string) core.Outbound {
	host, port, _ := net.SplitHostPort(p.addr)
	return core.Outbound{Tag: tag, Type: "http", Settings: map[string]any{"server": host, "server_port": port}}
}

// localProbeServer 是回环上的检查地址：回 status 并计数，返回地址与计数。
func localProbeServer(t *testing.T, status int) (M.Socksaddr, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return M.ParseSocksaddr(strings.TrimPrefix(srv.URL, "http://")), &hits
}

// probeAt 绕过 parseProbeURL，直接让成员检查 dest（回环上的测试服务器）。
func probeAt(r *Runtime, member string, dest M.Socksaddr) bool {
	return r.probeOnce(context.Background(), member, probeTarget{dest: dest, host: probeHost, path: "/generate_204"})
}

// direct 成员：allow_private_destinations 放开的是用户的目标，检查照样只连公网、不连本机。
func TestGroupProbeDirectIgnoresAllowPrivate(t *testing.T) {
	outbound.SetBlockPrivateDestinations(false)
	t.Cleanup(func() { outbound.SetBlockPrivateDestinations(true) })
	dest, hits := localProbeServer(t, http.StatusNoContent)
	r, err := Build(&core.Routing{Final: "g", Outbounds: []core.Outbound{{Tag: "g", Type: GroupType,
		Settings: map[string]any{"members": []any{DirectTag}, "probe_interval_s": 600}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if probeAt(r, DirectTag, dest) || hits.Load() != 0 {
		t.Fatalf("开关放开后 direct 的检查连到了回环：%d 次", hits.Load())
	}
	// 对照：开关确实放开了，用户经这个组的 direct 能连到同一个回环地址
	conn, err := r.DialTCP(context.Background(), route.Meta{UserID: 1, Network: "tcp"}, dest)
	if err != nil {
		t.Fatalf("对照：放开后用户应能连回环：%v", err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	_, _ = io.ReadAll(conn)
	_ = conn.Close()
	if hits.Load() != 1 {
		t.Fatalf("对照：用户连接应到达检查地址，hits=%d", hits.Load())
	}
}

// 只有 204 算成功：200 之类多半是被劫持的跳转页（公共 Wi-Fi 认证、运营商跳转），不能把成员判在线。
func TestGroupProbeOnlyAccepts204(t *testing.T) {
	proxy := newTunnelProxy(t)
	r, err := Build(&core.Routing{Final: "g", Outbounds: []core.Outbound{proxy.outbound("a"), {Tag: "g", Type: GroupType,
		Settings: map[string]any{"members": []any{"a"}, "probe_interval_s": 600}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ok204, _ := localProbeServer(t, http.StatusNoContent)
	ok200, hits200 := localProbeServer(t, http.StatusOK)
	if !probeAt(r, "a", ok204) {
		t.Fatal("对照：经代理检查回 204 应算成功")
	}
	if probeAt(r, "a", ok200) || hits200.Load() != 1 {
		t.Fatalf("回 200 不该算成功（检查到达 %d 次）", hits200.Load())
	}
}

// hotGroupCore 起一个入站：先用没有组的分流，再热换成有组的分流，返回热换上来的那一代运行时。
func hotGroupCore(t *testing.T) (*NativeCore, *core.InboundConfig, *Runtime) {
	t.Helper()
	fastGroupProbes(t)
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	cfg := &core.InboundConfig{Tag: "in", Protocol: "socks", Listen: "127.0.0.1", Port: reserveTCPPort(t), Raw: map[string]any{}}
	if err := c.ApplyInbound(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRouting("in", groupRouting("fallback", a, b)); err != nil {
		t.Fatal(err)
	}
	in, err := c.getInbound("in")
	if err != nil {
		t.Fatal(err)
	}
	in.plane.mu.RLock()
	rt := in.plane.current
	in.plane.mu.RUnlock()
	if rt.stopProbes == nil {
		t.Fatal("热换上来的分流应起了检查")
	}
	return c, cfg, rt
}

func waitProbesStopped(t *testing.T, rt *Runtime) {
	t.Helper()
	done := make(chan struct{})
	go func() { rt.probeWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("热换上来的那一代运行时没被关掉：检查循环还在跑")
	}
}

// 热换分流后删入站、重建入站、停内核，关的都必须是当前这一代（不然检查循环一直跑）。
func TestHotRoutingRuntimeClosedWithInbound(t *testing.T) {
	t.Run("删除", func(t *testing.T) {
		c, _, rt := hotGroupCore(t)
		if err := c.DelInbound("in"); err != nil {
			t.Fatal(err)
		}
		waitProbesStopped(t, rt)
	})
	t.Run("重建", func(t *testing.T) {
		c, cfg, rt := hotGroupCore(t)
		next := *cfg
		next.Port = reserveTCPPort(t)
		if err := c.ApplyInbound(&next, nil); err != nil {
			t.Fatal(err)
		}
		waitProbesStopped(t, rt)
	})
	t.Run("停内核", func(t *testing.T) {
		c, _, rt := hotGroupCore(t)
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		waitProbesStopped(t, rt)
	})
}

// 重建失败时恢复的旧入站要用热换后的分流（入站的 routing 快照跟着热换走），不能退回最初那份。
func TestHotRoutingKeptWhenRebuildRestores(t *testing.T) {
	c, cfg, _ := hotGroupCore(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	next := *cfg
	next.Port = busy.Addr().(*net.TCPAddr).Port
	err = c.ApplyInbound(&next, nil)
	if apply, ok := err.(*core.ConfigApplyError); !ok || !apply.PreviousPreserved {
		t.Fatalf("端口被占应启动失败并恢复旧入站，得 %v", err)
	}
	if got := c.GroupHealth("in"); len(got) != 2 {
		t.Fatalf("恢复的旧入站应带热换后的出站组，组健康 = %+v", got)
	}
}

// 调用方取消了就不换成员：再试下一个只会在已经放弃的连接上多拨一次，还会无谓叫醒检查。
func TestGroupDialStopsOnCallerCancel(t *testing.T) {
	g := &outboundGroup{members: []string{"a", "b"}, health: []*memberHealth{
		{tag: "a", kick: make(chan struct{}, 1)}, {tag: "b", kick: make(chan struct{}, 1)}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var tried []string
	_, err := groupDial(ctx, g, 1, func(tag string) (net.Conn, error) {
		tried = append(tried, tag)
		return nil, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || len(tried) != 1 {
		t.Fatalf("取消后应只试一个成员并报取消：试了 %v，err %v", tried, err)
	}
	if len(g.health[0].kick) != 0 {
		t.Fatal("取消不是成员故障，不该叫醒检查")
	}
}

// 叫醒检查有最小间隔：一大批连接同时失败只多查一次，不会把检查地址打成每连接一次。
func TestGroupProbeKickGap(t *testing.T) {
	fastGroupProbes(t)
	groupKickGap = time.Hour
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	r, err := Build(groupRouting("fallback", a, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	deadline := time.Now().Add(2 * time.Second)
	for a.probes.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		_, _ = r.DialTCP(context.Background(), route.Meta{UserID: 7, Network: "tcp"}, M.ParseSocksaddrHostPort(deadHost, 80))
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if n := a.probes.Load(); n != 2 {
		t.Fatalf("开头一次加上第一次叫醒，应正好查 2 次，查了 %d 次", n)
	}
}
