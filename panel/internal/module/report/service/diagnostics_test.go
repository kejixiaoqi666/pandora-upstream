package service

import (
	"context"
	"errors"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	"testing"
	"time"
)

type fakeRuntimeDiagnostics struct{ fail bool }

func (fakeRuntimeDiagnostics) BuildInfo() (string, string) { return "v1.2.3", "abc" }

func (f fakeRuntimeDiagnostics) RuntimeDiagnostics(context.Context) ([]DiagnosticField, error) {
	if f.fail {
		return nil, errors.New("private detail must not escape")
	}
	return []DiagnosticField{{Section: "serve", Key: "go", Label: "工具链", Value: "go1.26.10", Source: "runtime", State: StateOK}}, nil
}
func TestDiagnosticsPartialFailures(t *testing.T) {
	for _, fail := range []bool{false, true} {
		e := newTestEnv()
		e.svc.UseRuntimeDiagnostics(fakeRuntimeDiagnostics{fail: fail})
		e.svc.deps.Queues = fakeQueues{err: errors.New("Redis gone")}
		got, err := e.svc.Diagnostics(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.ObservedAt.IsZero() || len(got.Fields) == 0 {
			t.Fatal("缺采样时间或读数")
		}
		found := map[string]DiagnosticField{}
		for _, f := range got.Fields {
			found[f.Key] = f
		}
		if f := found["task_queues.workers"]; f.State != StateUnknown || f.Value == "0" {
			t.Fatalf("失败不能填 0：%+v", f)
		}
		if f := found["node_fabric.total"]; f.State != StateOK || f.Value != "0" {
			t.Fatalf("正常的真实 0 应保留：%+v", f)
		}
		if f := found["traffic_report_delay"]; f.State != StateUnknown || f.Value != "未采集" {
			t.Fatalf("缺观测应明确：%+v", f)
		}
		if fail && found["runtime"].Value != "读取失败" {
			t.Fatal("进程指标失败未显式反馈")
		}
	}
}

func (f *fakePorts) ServerDiagnostics(context.Context, time.Time) (nodesvc.ServerDiagnostics, error) {
	return nodesvc.ServerDiagnostics{}, f.err("ServerDiagnostics")
}

func TestServerDiagnosticsFailureVisible(t *testing.T) {
	e := newTestEnv()
	e.ports.errFor["ServerDiagnostics"] = errBoom
	got, err := e.svc.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got.Fields {
		if f.Key == "servers_stale" {
			if f.State != StateUnknown || f.Value != "读取失败" {
				t.Fatalf("%+v", f)
			}
			return
		}
	}
	t.Fatal("缺节点读取失败项")
}
