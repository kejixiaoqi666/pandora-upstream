package service

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func packedDay(end time.Time) time.Time {
	return end.Add(-time.Nanosecond).UTC().Truncate(24 * time.Hour)
}

func normDaily(p DailyPage) []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		out = append(out, fmt.Sprintf("%s|%d|%s|%s|%s|%s|%d|%s|%d|%d|%d|%d|%v", it.ServerID, it.NodeUID, it.Day.Format(time.DateOnly), it.Src, it.Inbound, it.Dst, it.Port,
			it.Network, it.Conns, it.Fail, it.FirstAt.UnixMicro(), it.LastAt.UnixMicro(), it.Spans))
	}
	slices.Sort(out)
	return out
}

// 旧日打包无损：打包前后同一查询返回同样的行（来源、目标、端口、协议、连接数、失败数、首末时间、活跃分钟），
// 原行被取走，来源与目标筛选在打包的日子上照常生效，缺口查询仍认得出账号用过的服务器；迟到的窗口再入账后重打包并进同一行。
func TestPackOldIsLosslessPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-5 * 24 * time.Hour) // 过了 PackHotDays、还在窗口登记保留期（7 天）里
	day := packedDay(end)
	udp := bucket(7, "2001:db8:1:2::5", "dns.example", 4, 0, end)
	udp.Network, udp.Port = "udp", 53
	w := window(end, bucket(7, "203.0.113.9", "Example.COM", 3, 1, end), bucket(7, "203.0.113.9", "other.test", 1, 0, end), udp, bucket(8, "203.0.113.9", "example.com", 9, 0, end))
	w.Gaps = []Gap{{Reason: "queue_full", Lost: 4}}
	w2 := window(end.Add(5*time.Minute), bucket(7, "203.0.113.9", "example.com", 2, 2, end.Add(5*time.Minute)))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w, w2}}); err != nil {
		t.Fatal(err)
	}
	q := DailyQuery{NodeUIDs: []int64{7}, From: day, To: day, Limit: 200}
	before, err := e.svc.ListDaily(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Items) != 3 || len(before.Gaps) != 1 {
		t.Fatalf("打包前应 3 行 1 条缺口，得 %d 行 %d 条缺口", len(before.Items), len(before.Gaps))
	}

	res, err := e.svc.PackOld(ctx, e.now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Units < 2 || res.Rows < 4 {
		t.Fatalf("应至少打包账号 7、8 两个单元共 4 行，得 %+v", res)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_daily WHERE node_uid IN (7, 8) AND day = ?::date`, day.Format(time.DateOnly)); n != 0 {
		t.Fatalf("原行应被取走，还剩 %d", n)
	}
	after, err := e.svc.ListDaily(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if b, a := normDaily(before), normDaily(after); !slices.Equal(a, b) || before.Total != after.Total {
		t.Fatalf("打包前后读出应一致:\n前 %v (%d)\n后 %v (%d)", b, before.Total, a, after.Total)
	}
	if len(after.Gaps) != 1 || after.Gaps[0].ServerID != server {
		t.Fatalf("缺口应仍按打包块里的服务器查得到: %+v", after.Gaps)
	}
	// 筛选在冷表上生效
	q.Src = "203.0.113.9"
	if p, err := e.svc.ListDaily(ctx, q); err != nil || len(p.Items) != 2 {
		t.Fatalf("来源筛选应 2 行，得 %d，err %v", len(p.Items), err)
	}
	q.Src, q.Dst = "", "OTHER"
	if p, err := e.svc.ListDaily(ctx, q); err != nil || len(p.Items) != 1 || p.Items[0].Dst != "other.test" {
		t.Fatalf("目标筛选应命中 other.test，得 %+v err %v", p.Items, err)
	}
	// 分页横跨冷表
	q.Dst, q.Limit, q.Offset = "", 2, 2
	if p, err := e.svc.ListDaily(ctx, q); err != nil || len(p.Items) != 1 || p.Total != 3 {
		t.Fatalf("第二页应 1 行、总数 3，得 %d 行 总数 %d err %v", len(p.Items), p.Total, err)
	}

	// 重跑不再打包；迟到的窗口落回热表，读出两边都在，再打包并进同一行（连接数相加）
	if res, err := e.svc.PackOld(ctx, e.now); err != nil || res.Units != 0 {
		t.Fatalf("重跑应无事可做，得 %+v err %v", res, err)
	}
	late := window(end.Add(10*time.Minute), bucket(7, "203.0.113.9", "other.test", 5, 0, end.Add(10*time.Minute)))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{late}}); err != nil {
		t.Fatal(err)
	}
	q = DailyQuery{NodeUIDs: []int64{7}, From: day, To: day, Limit: 200}
	if p, _ := e.svc.ListDaily(ctx, q); len(p.Items) != 4 {
		t.Fatalf("迟到窗口入账后冷热并读应 4 行，得 %d", len(p.Items))
	}
	if _, err := e.svc.PackOld(ctx, e.now); err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.ListDaily(ctx, q)
	if err != nil || len(p.Items) != 3 {
		t.Fatalf("重打包后应并回 3 行，得 %d err %v", len(p.Items), err)
	}
	for _, it := range p.Items {
		if it.Dst == "other.test" && it.Conns != 6 {
			t.Fatalf("other.test 应并成连接数 6，得 %+v", it)
		}
	}
	// 保留期清理跟着走
	if _, err := e.svc.PurgeRetention(ctx, "access_packed_daily", e.now.AddDate(0, 0, 200), 100); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_packed_daily WHERE node_uid IN (7, 8)`); n != 0 {
		t.Fatalf("过期应被清掉，剩 %d", n)
	}
}
