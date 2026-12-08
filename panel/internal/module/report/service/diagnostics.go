package service

import (
	"context"
	"fmt"
	"time"
)

// DiagnosticField 是不含地址、身份和秘密的运维聚合值；读不到用 unknown，不填假 0。
type DiagnosticField struct{ Section, Key, Label, Value, Unit, Source, State string }

// RuntimeDiagnostics 只在 serve 注入，worker 和 CLI 不要求装配。
type RuntimeDiagnostics interface {
	RuntimeDiagnostics(context.Context) ([]DiagnosticField, error)
	// BuildInfo 是 serve 进程的版本号与构建提交，拿不到的为空串
	BuildInfo() (version, commit string)
}

// Diagnostics 是按需读取的故障报告快照，组件健康数据沿用最长 30 秒缓存。
type Diagnostics struct {
	ObservedAt time.Time
	Fields     []DiagnosticField
}

// UseRuntimeDiagnostics 装配 serve 的只读本进程指标。
func (s *Service) UseRuntimeDiagnostics(d RuntimeDiagnostics) { s.diagnostics = d }

// Diagnostics 聚合 serve、worker、节点摘要；失败与未采集明确可见，不影响其他部分。
func (s *Service) Diagnostics(ctx context.Context) (Diagnostics, error) {
	out := Diagnostics{ObservedAt: s.now(), Fields: []DiagnosticField{}}
	if s.diagnostics != nil {
		fields, err := s.diagnostics.RuntimeDiagnostics(ctx)
		if err == nil {
			out.Fields = append(out.Fields, fields...)
		} else {
			out.Fields = append(out.Fields, DiagnosticField{Section: "serve", Key: "runtime", Label: "进程指标", Value: "读取失败", Source: "serve 本进程", State: StateUnknown})
		}
	} else {
		out.Fields = append(out.Fields, DiagnosticField{Section: "serve", Key: "runtime", Label: "进程指标", Value: "未接入", Source: "serve 本进程", State: StateUnknown})
	}
	st, err := s.SystemStatus(ctx)
	if err != nil {
		return out, err
	}
	for _, m := range []struct{ section, component, key, label, unit string }{
		{"serve", "redis", "latency_ms", "Redis 往返", "ms"}, {"serve", "sse", "connections", "SSE 连接", "条"},
		{"worker", "task_queues", "workers", "worker 进程", "个"}, {"worker", "task_queues", "pending", "等待任务", "个"},
		{"worker", "task_queues", "active", "执行中任务", "个"}, {"worker", "task_queues", "retry", "等待重试", "个"},
		{"worker", "task_queues", "archived", "死信（保留期内）", "个"}, {"worker", "task_queues", "failed_today", "今天失败次数（UTC）", "次"},
		{"worker", "task_queues", "oldest_wait_seconds", "最老任务等待", "秒"}, {"worker", "jobs", "last_run_minutes", "距最近数据巡检", "分钟"},
		{"node", "node_fabric", "total", "在役节点", "个"}, {"node", "node_fabric", "online", "心跳在线节点", "个"},
		{"node", "node_fabric", "config_lagging", "配置未同步节点", "个"},
	} {
		f := DiagnosticField{Section: m.section, Key: m.component + "." + m.key, Label: m.label, Unit: m.unit, Value: "读取失败或未采集", Source: "系统状态 / " + m.component + "（缓存至多 30 秒）", State: StateUnknown}
		for _, c := range st.Components {
			if c.Key != m.component {
				continue
			}
			var v any
			if m.key == "latency_ms" && c.LatencyMS != nil {
				v = *c.LatencyMS
			} else {
				v = c.Metrics[m.key]
			}
			if v != nil {
				f.Value, f.State = fmt.Sprint(v), c.State
			}
			break
		}
		out.Fields = append(out.Fields, f)
	}
	if w, ok := s.deps.Queues.(interface {
		WorkerDiagnostics(context.Context) ([]DiagnosticField, error)
	}); ok {
		fields, err := w.WorkerDiagnostics(ctx)
		out.Fields = append(out.Fields, fields...)
		if err != nil {
			out.Fields = append(out.Fields, DiagnosticField{Section: "worker", Key: "worker_runtime", Label: "worker 观测", Value: "读取失败", Source: "在线 worker 快照与调度心跳", State: StateUnknown})
		}
	} else {
		out.Fields = append(out.Fields, DiagnosticField{Section: "worker", Key: "worker_runtime", Label: "worker 观测", Value: "未接入", Source: "在线 worker 快照与调度心跳", State: StateUnknown})
	}
	servers, serverErr := s.deps.Nodes.ServerDiagnostics(ctx, s.now())
	for _, m := range []struct {
		key, label string
		value      int64
	}{
		{"servers_ready", "就绪服务器", servers.Ready}, {"servers_stale", "服务中但心跳失联服务器", servers.Stale},
		{"servers_draining", "排空服务器", servers.Draining}, {"servers_retired", "退役服务器", servers.Retired},
		{"servers_identity_lost", "服务中但无有效接入身份", servers.IdentityLost},
	} {
		f := DiagnosticField{Section: "node", Key: m.key, Label: m.label, Value: fmt.Sprint(m.value), Unit: "台", Source: "node 属主服务器与有效身份聚合；失联门槛 90 秒", State: StateOK}
		if serverErr != nil {
			f.Value, f.State = "读取失败", StateUnknown
		}
		out.Fields = append(out.Fields, f)
	}
	// 现有协议没有准确观测，不能拿心跳或配置落后数冒充同步耗时。
	for _, m := range []struct{ section, key, label string }{

		{"node", "traffic_report_delay", "流量上报延迟"},
	} {
		out.Fields = append(out.Fields, DiagnosticField{Section: m.section, Key: m.key, Label: m.label, Value: "未采集", Source: "暂无准确观测来源", State: StateUnknown})
	}
	return out, nil
}
