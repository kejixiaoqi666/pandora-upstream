package app

import (
	"context"
	"fmt"
	goruntime "runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	migrations "github.com/aegispanel/aegis/db/migrations"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/prometheus/client_golang/prometheus"
)

// reportRuntime 只输出白名单指标的聚合值，不输出标签、地址和身份。
type reportRuntime struct {
	reg      prometheus.Gatherer
	sessions *nodesvc.Sessions
	started  time.Time
}

// BuildInfo 给系统状态页显示这个 serve 进程的版本号与构建提交。
func (reportRuntime) BuildInfo() (version, commit string) { return buildIdentity() }

func (a reportRuntime) RuntimeDiagnostics(ctx context.Context) ([]reportsvc.DiagnosticField, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []reportsvc.DiagnosticField{}
	add := func(key, label, value, unit, source string) {
		out = append(out, reportsvc.DiagnosticField{Section: "serve", Key: key, Label: label, Value: value, Unit: unit, Source: source, State: reportsvc.StateOK})
	}
	add("go", "Go 工具链", goruntime.Version(), "", "runtime.Version")
	add("max_migration", "二进制最大迁移（非数据库当前版本）", strconv.FormatInt(migrations.MaxVersion(), 10), "", "内嵌 goose SQL 文件名")
	add("uptime", "运行时长", strconv.FormatInt(int64(time.Since(a.started).Seconds()), 10), "秒", "serve 启动时刻")
	version := buildVersion
	if version == "" {
		version = "未记录（不是发版脚本构建的）"
	}
	add("version", "版本", version, "", "发版脚本注入（-ldflags -X）")
	if buildVersion == "" {
		out[len(out)-1].State = reportsvc.StateUnknown
	}
	var settings []debug.BuildSetting
	if bi, ok := debug.ReadBuildInfo(); ok {
		settings = bi.Settings
	}
	revision, source, known := buildRevision(buildCommit, settings)
	add("revision", "构建提交", revision, "", source)
	if !known {
		out[len(out)-1].State = reportsvc.StateUnknown
	}
	families, err := a.reg.Gather()
	if err != nil {
		return nil, err
	}
	sum := func(name string) (float64, bool) {
		var n float64
		found := false
		for _, f := range families {
			if f.GetName() != name {
				continue
			}
			for _, m := range f.Metric {
				if m.Gauge != nil {
					n += m.Gauge.GetValue()
					found = true
				} else if m.Counter != nil {
					n += m.Counter.GetValue()
					found = true
				}
			}
		}
		return n, found
	}
	for _, m := range []struct{ name, key, label, unit string }{
		{"pandora_http_inflight_requests", "http_active", "活跃 HTTP 请求（含长连接）", "个"},
		{"pandora_node_sessions", "node_sessions", "在线节点会话（所有传输）", "条"},
		{"go_sql_in_use_connections", "db_in_use", "serve 数据库连接占用", "条"},
		{"go_sql_idle_connections", "db_idle", "serve 数据库空闲连接", "条"},
		{"go_sql_max_open_connections", "db_max", "serve 数据库连接上限", "条"},
	} {
		if v, ok := sum(m.name); ok {
			add(m.key, m.label, fmt.Sprint(v), m.unit, "Prometheus / "+m.name)
		} else {
			out = append(out, reportsvc.DiagnosticField{Section: "serve", Key: m.key, Label: m.label, Value: "未采集", Unit: m.unit, Source: "Prometheus / " + m.name, State: reportsvc.StateUnknown})
		}
	}
	// 合并全路由的累积直方图；SSE 等连接结束才进入耗时统计，不称为最近一分钟的精确分位。
	buckets := map[float64]uint64{}
	var count uint64
	for _, f := range families {
		if f.GetName() != "pandora_http_request_duration_seconds" {
			continue
		}
		for _, m := range f.Metric {
			h := m.Histogram
			if h == nil {
				continue
			}
			count += h.GetSampleCount()
			for _, b := range h.Bucket {
				buckets[b.GetUpperBound()] += b.GetCumulativeCount()
			}
		}
	}
	for _, p := range []float64{0.5, 0.95, 0.99} {
		f := reportsvc.DiagnosticField{Section: "serve", Key: fmt.Sprintf("http_p%.0f", p*100), Label: fmt.Sprintf("HTTP P%.0f（进程累计估计）", p*100), Value: "暂无已完成请求", Unit: "ms", Source: "Prometheus 累积 histogram，桶内插值，超过最高桶仅给下界", State: reportsvc.StateUnknown}
		if count > 0 {
			v, lower := histogramQuantile(buckets, count, p)
			f.Value = fmt.Sprintf("%.2f", v*1000)
			if lower {
				f.Value = "≥ " + f.Value
			}
			f.State = reportsvc.StateOK
		}
		out = append(out, f)
	}
	if a.sessions != nil {
		out = append(out, nodeSessionFields(a.sessions.Diagnostics())...)
	}
	return out, nil
}

// histogramQuantile 用现有固定桶做线性插值，溢出最高桶时明确返回下界，不伪装成精确耗时。
func histogramQuantile(buckets map[float64]uint64, count uint64, p float64) (float64, bool) {
	bounds := make([]float64, 0, len(buckets))
	for b := range buckets {
		bounds = append(bounds, b)
	}
	slices.Sort(bounds)
	var prev float64
	var n uint64
	target := float64(count) * p
	for _, b := range bounds {
		cur := buckets[b]
		if float64(cur) >= target && cur > n {
			return prev + (b-prev)*(target-float64(n))/float64(cur-n), false
		}
		prev, n = b, cur
	}
	return prev, true
}

func nodeSessionFields(st nodesvc.SessionDiagnostics) []reportsvc.DiagnosticField {
	out := []reportsvc.DiagnosticField{}
	add := func(key, label, value, unit, source, state string) {
		out = append(out, reportsvc.DiagnosticField{Section: "node", Key: key, Label: label, Value: value, Unit: unit, Source: source, State: state})
	}
	add("config_generation", "配置计算代次上界（非已应用）", strconv.FormatUint(st.ConfigSeq, 10), "", "在线会话 cfgSeq 最大值，进程重启归零", reportsvc.StateOK)
	add("users_generation", "名单计算代次上界（非已应用）", strconv.FormatUint(st.UsersSeq, 10), "", "在线会话 usersSeq 最大值，进程重启归零", reportsvc.StateOK)
	add("users_pending", "等待名单回执", strconv.Itoa(st.PendingUsers), "份", "最新已出队名单与确认版本对比", reportsvc.StateOK)
	add("users_oldest_wait", "当前最久等待名单回执", fmt.Sprintf("%.1f", st.OldestUsersWait.Seconds()), "秒", "不同版本名单出队至今，重发不重置", reportsvc.StateOK)
	value, state := "未收到可关联的成功回执", reportsvc.StateUnknown
	if !st.LastUsersAckAt.IsZero() {
		value = fmt.Sprintf("%.2f", float64(st.LastUsersAck)/float64(time.Millisecond))
		state = reportsvc.StateOK
	}
	add("users_sync_delay", "最近名单出队到成功回执", value, "ms", "同一在线会话的当前版本匹配；包括网络与应用耗时", state)
	value, state = "尚未收到上报", reportsvc.StateUnknown
	if !st.LastTrafficAt.IsZero() {
		value = st.LastTrafficAt.UTC().Format(time.RFC3339)
		state = reportsvc.StateOK
	}
	add("traffic_last_received", "最近收到流量上报", value, "", "面板接收时刻；不是采样至接收的延迟", state)
	names := make([]string, 0, len(st.Features))
	for f := range st.Features {
		names = append(names, f)
	}
	slices.Sort(names)
	parts := []string{}
	for _, f := range names {
		parts = append(parts, fmt.Sprintf("%s %d/%d", f, st.Features[f], st.Sessions))
	}
	capabilities, capState := strings.Join(parts, "；"), reportsvc.StateOK
	if capabilities == "" {
		capabilities = "在线实例未协商可选能力"
	}
	if st.Sessions == 0 {
		capabilities, capState = "没有在线会话", reportsvc.StateUnknown
	}
	add("capabilities", "在线实例协商能力", capabilities, "", "Hello 与面板已知能力交集 / 在线会话数", capState)
	for _, transport := range []string{nodesvc.TransportGRPC, nodesvc.TransportWebSocket, nodesvc.TransportHTTPS} {
		add("transport_"+transport, "当前 "+transport+" 会话", strconv.Itoa(st.Transports[transport]), "条", "当前在途会话，结束中的不算", reportsvc.StateOK)
	}
	return out
}
