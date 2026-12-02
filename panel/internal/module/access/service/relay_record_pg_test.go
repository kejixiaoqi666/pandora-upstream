package service

import (
	"fmt"
	"testing"
	"time"
)

// 自家中转的真实地址不丢：同一个中转 IP 当天的多个账号、多个目标合成一行（连接数、失败数照加、不带账号目标），
// access_daily 里仍是占位行；真用户来源不进这张表。
func TestIngestRecordsRelayIPPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	var bs []Bucket
	for uid := int64(1); uid <= relayMinUsers; uid++ {
		bs = append(bs, bucket(uid, "198.51.100.7", "example.com", 2, 1, end))
	}
	bs = append(bs, bucket(1, "198.51.100.7", "other.example", 3, 0, end), bucket(99, "203.0.113.9", "example.com", 4, 0, end))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, bs...)}}); err != nil {
		t.Fatal(err)
	}
	q := `SELECT %s FROM access_relay_daily WHERE server_id = ? AND host(src) = ?`
	if n := e.count(t, ctx, `SELECT count(*) FROM access_relay_daily WHERE server_id = ?`, server); n != 1 {
		t.Fatalf("只有中转 IP 进这张表，应 1 行，得 %d", n)
	}
	if n := e.count(t, ctx, fmt.Sprintf(q, "conns"), server, "198.51.100.7"); n != 2*relayMinUsers+3 {
		t.Fatalf("连接数应合计 %d，得 %d", 2*relayMinUsers+3, n)
	}
	if n := e.count(t, ctx, fmt.Sprintf(q, "fail"), server, "198.51.100.7"); n != relayMinUsers {
		t.Fatalf("失败数应合计 %d，得 %d", relayMinUsers, n)
	}
	// 再入一个新窗口：同键累加
	end2 := end.Add(5 * time.Minute)
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end2, bs[:relayMinUsers]...)}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, fmt.Sprintf(q, "conns"), server, "198.51.100.7"); n != 4*relayMinUsers+3 {
		t.Fatalf("第二个窗口应继续累加，得 %d", n)
	}
	// 保留期清理跟着走
	if _, err := e.svc.PurgeRetention(ctx, "access_relay_daily", e.now.AddDate(0, 0, 200), 100); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_relay_daily WHERE server_id = ?`, server); n != 0 {
		t.Fatalf("过期应被清掉，剩 %d", n)
	}
}

// 历史回填函数：当天服务 >= 阈值账号的来源并成占位行、真实地址记进中转记录；真用户与别的日子不动；重跑不重复累加。
func TestRelayBackfillFunctionPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	var bs []Bucket
	for uid := int64(1); uid <= 3; uid++ {
		bs = append(bs, bucket(uid, "198.51.100.7", "example.com", 2, 1, end), bucket(uid, "198.51.100.8", "example.com", 1, 0, end))
	}
	bs = append(bs, bucket(99, "203.0.113.9", "example.com", 4, 0, end))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, bs...)}}); err != nil {
		t.Fatal(err)
	}
	day := end.Add(-time.Nanosecond).UTC().Format(time.DateOnly)
	rows := `SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`
	if n := e.count(t, ctx, rows, server); n != 7 {
		t.Fatalf("回填前应 7 行，得 %d", n)
	}
	// 阈值调成 3：两个中转 IP 各服务 3 个账号，真用户只有 1 个
	for i := 0; i < 2; i++ { // 第二次是重跑，不应再变
		e.count(t, ctx, `SELECT access_relay_backfill(?::date, 3)`, day)
	}
	if n := e.count(t, ctx, rows, server); n != 4 {
		t.Fatalf("回填后应并成 4 行（3 个账号的占位行 + 真用户 1 行），得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT sum(conns) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND host(src) = '0.0.0.0'`, server); n != 9 {
		t.Fatalf("占位行连接数应为 2*3+1*3=9，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_relay_daily WHERE server_id = ?`, server); n != 2 {
		t.Fatalf("应记两个中转 IP，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT conns FROM access_relay_daily WHERE server_id = ? AND host(src) = '198.51.100.7'`, server); n != 6 {
		t.Fatalf("198.51.100.7 连接数应为 6（重跑不重复），得 %d", n)
	}
}
