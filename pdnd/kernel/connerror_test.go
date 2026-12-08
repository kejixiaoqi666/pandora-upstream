package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/aegispanel/nodeagent/kernel/base"

	"github.com/sagernet/quic-go"
)

func TestReportAdapterConnErrorSkipsNormalEndings(t *testing.T) {
	var got []ConnError
	reporter := connErrorReporter{hook: func(ev ConnError) { got = append(got, ev) }, tag: "t", protocol: "vless"}
	for _, err := range []error{nil, io.EOF, net.ErrClosed, fmt.Errorf("x: %w", context.Canceled)} {
		reporter.addr(StageSession, nil, err)
	}
	if len(got) != 0 {
		t.Fatalf("正常收尾被当成失败上报: %+v", got)
	}
	reporter.addr(StageSession, nil, errors.New("vless 用户未授权"))
	if len(got) != 1 || got[0].Tag != "t" || got[0].Protocol != "vless" || got[0].Stage != StageSession {
		t.Fatalf("上报内容不对: %+v", got)
	}
	// 零值 reporter（测试里直接构造的适配器）必须是空操作。
	connErrorReporter{}.conn(StageSession, nil, errors.New("boom"))
}

func TestSingConnErrorLoggerFiltersQUICNormalClose(t *testing.T) {
	var got []ConnError
	reporter := connErrorReporter{hook: func(ev ConnError) { got = append(got, ev) }, tag: "t", protocol: "tuic"}
	bridge := newSingConnErrorLogger(reporter, markTUICAuthError)
	bridge.Debug("debug 级别不该上报")
	bridge.Warn("warn 级别不该上报")
	bridge.Error(fmt.Errorf("send heartbeat: %w", &quic.ApplicationError{Remote: true, ErrorCode: 0}))
	bridge.Error(fmt.Errorf("idle: %w", &quic.IdleTimeoutError{}))
	if len(got) != 0 {
		t.Fatalf("正常的 QUIC 收尾被当成失败上报: %+v", got)
	}
	bridge.Error(errors.New("connection failed: handle uni stream: authentication: token mismatch"))
	bridge.Error("seek frame type", ": ", "bad")
	if len(got) != 2 {
		t.Fatalf("Error 级日志没有上报: %+v", got)
	}
	if base.ClassifyConnError(got[0].Err) != base.ConnErrAuth || base.ClassifyConnError(got[1].Err) != base.ConnErrProtocol {
		t.Fatalf("分类不对: %v / %v", got[0].Err, got[1].Err)
	}
}
