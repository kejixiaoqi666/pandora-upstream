package service

// 扫描关联的来源（scanner_sources.go）的 PostgreSQL 集成测试：只算扫描类场景、够事件数、在回看窗口内。

import (
	"testing"
	"time"
)

func TestScannerSourcesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	hour := e.svc.now().Truncate(time.Hour)
	ins := func(at time.Time, source string, scenario, events int) {
		t.Helper()
		e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count) VALUES (?, ?, ?, ?, ?)`,
			at, server, source, scenario, events)
	}
	ins(hour, "198.51.100.3", 11, 5)                  // 内核层端口扫描：算
	ins(hour.Add(-time.Hour), "198.51.100.3", 12, 1)  // 同一来源的指纹命中：并进来
	ins(hour, "198.51.100.4", 3, 50)                  // 握手失败：真用户也会触发，不算扫描类
	ins(hour, "198.51.100.5", 9, 2)                   // 多端口探测但事件不够
	ins(hour.AddDate(0, 0, -9), "198.51.100.6", 9, 9) // 回看窗口之外

	srcs, err := e.svc.ScannerSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 {
		t.Fatalf("只该有 198.51.100.3：%+v", srcs)
	}
	s := srcs[0]
	if s.Source != "198.51.100.3" || s.Events != 6 || len(s.Scenarios) != 2 || s.Scenarios[0] != 11 || s.Scenarios[1] != 12 {
		t.Fatalf("扫描来源：%+v", s)
	}
	if !s.LastSeen.Equal(hour.Add(time.Hour)) {
		t.Fatalf("最近出现应是最后一个小时桶的结束 %v，得 %v", hour.Add(time.Hour), s.LastSeen)
	}
}
