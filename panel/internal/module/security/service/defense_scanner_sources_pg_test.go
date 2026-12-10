package service

// 扫描关联的来源（scanner_sources.go）的 PostgreSQL 集成测试：只算扫描类场景、够事件数、在回看窗口内。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeSharedExitChecker map[string][]uuid.UUID

func (f fakeSharedExitChecker) SharedSourceHolders(_ context.Context, ips []string, _ int) (map[string][]uuid.UUID, error) {
	out := make(map[string][]uuid.UUID, len(ips))
	for _, ip := range ips {
		if subs, ok := f[ip]; ok {
			out[ip] = subs
		}
	}
	return out, nil
}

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

	// 自家标记网段（node_defense_own_sources）与 >=3 订阅共用的公共中转出口应从扫描关联来源中剔除并记录抑制数
	ins(hour, "203.0.113.88", 11, 8) // 自家机器标记网段
	ins(hour, "198.51.100.99", 9, 7) // 3 个订阅共用的公共出口
	if _, err := e.svc.CreateOwnSource(ctx, "203.0.113.88/32", "自建入口中转"); err != nil {
		t.Fatal(err)
	}
	subA, subB, subC := uuid.New(), uuid.New(), uuid.New()
	e.svc.UseSharedExitChecker(fakeSharedExitChecker{
		"198.51.100.99": {subA, subB, subC},
		"198.51.100.3":  {subA}, // 仅 1 个订阅独占使用：仍保留关联
	})
	srcs, err = e.svc.ScannerSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].Source != "198.51.100.3" {
		t.Fatalf("净化后应只剩独占扫描源 198.51.100.3，得 %+v", srcs)
	}
	suppressed := e.svc.LastSuppressedScannerSubs()
	if suppressed[subA] != 1 || suppressed[subB] != 1 || suppressed[subC] != 1 {
		t.Fatalf("应记录共用出口抑制订阅明细：%+v", suppressed)
	}
}
