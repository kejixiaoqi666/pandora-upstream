package kernel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
)

// 三协议（hy3 / fless / fraw）各一条「经真实适配器代码」触发的防御场景：
// 失败点走的是适配器自己的 connErr 上报，不是测试直接灌信号；断言来源真的进了失败漏斗并计分。

func TestDefenseHY3RejectHandlerFeedsFunnel(t *testing.T) {
	g, _ := newTestGuard(t)
	h := hysteria2RejectHandler(newConnErrorReporter(AdapterHooks{}, InboundSpec{}, "hy3"))

	before := ScenarioCounts()
	req := httptest.NewRequest(http.MethodPost, "https://hysteria/auth", nil)
	req.RemoteAddr = "192.0.2.50:5000"
	req.Header.Set("Hysteria-Auth", "wrong-fixture-credential")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("对探测者仍应是 404，实际 %d", rec.Code)
	}
	scenarioWait(t, ScenarioAuthFail, before, time.Second)
	if scoreOf(g, "192.0.2.50") <= 0 {
		t.Fatal("hy3 认证被拒应给来源计分")
	}

	before = ScenarioCounts()
	probe := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
	probe.RemoteAddr = "192.0.2.51:5000"
	h.ServeHTTP(httptest.NewRecorder(), probe)
	scenarioWait(t, ScenarioProtocolGarbage, before, time.Second)
	if scoreOf(g, "192.0.2.51") <= 0 {
		t.Fatal("hy3 的非认证 HTTP/3 探测应给来源计分")
	}
}

func TestDefenseFlessIdentityMismatchFeedsFunnel(t *testing.T) {
	g, _ := newTestGuard(t)
	value, err := newFlessAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*flessAdapter)
	defer a.Close()
	if err := a.AddUsers([]core.User{{ID: 9911, UUID: "first-public-fixture"}, {ID: 9912, UUID: "second-public-fixture"}}); err != nil {
		t.Fatal(err)
	}
	a.connErr = newConnErrorReporter(AdapterHooks{}, InboundSpec{}, "fless")
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ctx = auth.ContextWithUser(ctx, "second-public-fixture")
	ctx = context.WithValue(ctx, flessIdentityKey{}, int64(9911))
	ctx = context.WithValue(ctx, flessOuterKey{}, right)

	before := ScenarioCounts()
	conn := addrConn{Conn: right, addr: tcpAddr("192.0.2.60")}
	a.NewConnectionEx(ctx, conn, M.ParseSocksaddr("192.0.2.60:12345"), M.ParseSocksaddr("target.example.test:443"), nil)
	if c, err := flesswire.ConfirmStream(ctx, left); err == nil {
		_ = c.Close()
		t.Fatal("票据用户与内层用户不一致仍可建目标")
	}
	scenarioWait(t, ScenarioAuthFail, before, time.Second)
	if scoreOf(g, "192.0.2.60") <= 0 {
		t.Fatal("fless 身份不一致应给来源计分")
	}
}

func TestDefenseFrawGarbageStreamFeedsFunnel(t *testing.T) {
	g, _ := newTestGuard(t)
	value, err := newFrawAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*frawAdapter)
	defer a.Close()
	a.connErr = newConnErrorReporter(AdapterHooks{}, InboundSpec{}, "fraw")
	server, client := net.Pipe()
	defer server.Close()
	go func() {
		junk := make([]byte, 64)
		for i := range junk {
			junk[i] = 0xFF
		}
		_, _ = client.Write(junk)
		_ = client.Close()
	}()

	before := ScenarioCounts()
	a.handleFrawStream(t.Context(), server, core.User{ID: 9921, UUID: "fraw-public-fixture"}, M.ParseSocksaddr("192.0.2.70:4000"))
	if d := scenarioDiff(before, ScenarioCounts()); len(d) == 0 {
		t.Fatal("fraw 收到乱码请求没有经漏斗产生任何信号")
	}
	if scoreOf(g, "192.0.2.70") <= 0 {
		t.Fatal("fraw 乱码请求应给来源计分")
	}
}

// 客户端断线重连风暴不被当成扫描：
//  1. 正常收尾类错误（EOF、已关闭、取消、限额、上游失败）一个分都不计，来源也不进表；
//  2. 认证成功过的来源即便连续出现重置，级别仍是 0、握手不被限、不被拖延。
func TestDefenseReconnectStormIsNotScan(t *testing.T) {
	g, _ := newTestGuard(t, allEnforce)

	benign := []error{
		io.EOF,
		net.ErrClosed,
		context.Canceled,
		base.MarkConnError(base.ConnErrLimit, errors.New("limit fixture")),
		base.MarkConnError(base.ConnErrUpstream, errors.New("upstream fixture")),
	}
	for i := 0; i < 400; i++ {
		for _, e := range benign {
			reportAdapterConnErrorAddr(nil, "storm", "hy3", StageSession, tcpAddr("192.0.2.80"), e)
		}
	}
	if got := scoreOf(g, "192.0.2.80"); got > 0 {
		t.Fatalf("正常收尾类错误不该计分，得 %v", got)
	}

	g.markGood("192.0.2.81")
	for i := 0; i < 400; i++ {
		reportAdapterConnErrorAddr(nil, "storm", "fless", StageSession, tcpAddr("192.0.2.81"), base.MarkConnError(base.ConnErrReset, errors.New("reset fixture")))
	}
	if lv := levelOfSource(g, "192.0.2.81"); lv != 0 {
		t.Fatalf("已认证来源重连风暴不该被处置，级别 %d", lv)
	}
	var slot guardSlot
	if d := g.tarpit(tcpAddr("192.0.2.81"), &slot); d != 0 {
		t.Fatalf("已认证来源不该被拖延，%v", d)
	}
	slot.release()
	for i := 0; i < sourceHandshakeMax*2; i++ {
		var s guardSlot
		if !g.acquireHandshake(tcpAddr("192.0.2.81"), &s) {
			t.Fatalf("已认证来源握手被限（第 %d 次）", i)
		}
		defer s.release()
	}
}
