package service

// 访问留证入账（service.go）的 PostgreSQL 集成测试。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/aegispanel/aegis/internal/module/access/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

type env struct {
	svc *Service
	row func(ctx context.Context, q string, args ...any) *sql.Row
	now time.Time
}

func newEnv(t *testing.T) (*env, context.Context, uuid.UUID) {
	t.Helper()
	d := testkit.DB(t)
	svc := New(repo.New(d), tx.NewManager(d))
	svc.UseSwitches(fixedSwitch(true)) // 缺省关（迁移 00209）；这些用例测的是开着以后的入账
	now := time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute)
	svc.now = func() time.Time { return now }
	e := &env{svc: svc, now: now, row: func(ctx context.Context, q string, args ...any) *sql.Row { return d.Conn(ctx).Raw(q, args...).Row() }}
	ctx := testkit.TxCtx(t, d)
	var server uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name) VALUES (?) RETURNING id`, "acc-"+uuid.NewString()[:8]).Scan(&server); err != nil {
		t.Fatal(err)
	}
	return e, ctx, server
}

// fixedSwitch 是一个取值固定的开关读取端。
type fixedSwitch bool

func (f fixedSwitch) SwitchEnabled(context.Context, string) (bool, error) { return bool(f), nil }

func (e *env) count(t *testing.T, ctx context.Context, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.row(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	return n
}

func bucket(uid int64, src, dst string, conns, fail uint32, at time.Time) Bucket {
	return Bucket{NodeUID: uid, Src: netip.MustParseAddr(src), Inbound: "in-1", Dst: dst, Port: 443, Network: "tcp",
		Conns: conns, Fail: fail, First: at.Add(-2 * time.Minute), Last: at.Add(-time.Minute)}
}

func window(end time.Time, buckets ...Bucket) Window {
	return Window{Start: end.Add(-5 * time.Minute), End: end, Buckets: buckets}
}

// 入账：同一天同键的桶累加，来源不并网段，目标不合并；窗口、缺口、健康一并写入。
func TestIngestAccessStoresAndMergesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	w1 := window(end, bucket(7, "203.0.113.9", "Example.COM", 3, 1, end), bucket(7, "203.0.113.9", "other.test", 1, 0, end))
	w1.Gaps = []Gap{{Reason: "queue_full", Lost: 4}}
	w2 := window(end.Add(5*time.Minute), bucket(7, "203.0.113.9", "example.com", 2, 2, end.Add(5*time.Minute)),
		bucket(7, "2001:db8:1:2::5", "example.com", 1, 0, end))
	skipped, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w1, w2}, Stats: &Stats{Queued: 9, LostQueueFull: 4, PendingBuckets: 2}})
	if err != nil || skipped != 0 {
		t.Fatalf("IngestAccess: skipped=%d err=%v", skipped, err)
	}
	if n := e.count(t, ctx, `SELECT conns FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'example.com' AND host(src) = '203.0.113.9'`, server); n != 5 {
		t.Fatalf("同键应累加成 5，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT fail FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'example.com' AND host(src) = '203.0.113.9'`, server); n != 3 {
		t.Fatalf("失败数应累加成 3，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`, server); n != 3 {
		t.Fatalf("应有 3 行（两个目标、一个 IPv6 来源，来源不并 /64），得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_windows WHERE server_id = ?`, server); n != 2 {
		t.Fatalf("应登记 2 个窗口，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT lost FROM access_gaps WHERE server_id = ? AND reason = 'queue_full'`, server); n != 4 {
		t.Fatalf("缺口应入库，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT lost_queue_full FROM access_status WHERE server_id = ?`, server); n != 4 {
		t.Fatalf("健康数应入库，得 %d", n)
	}
}

// 幂等：同一个窗口重发（含内容里夹新窗口）只入账一次。
func TestIngestAccessIsIdempotentPerWindowPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	w1 := window(end, bucket(7, "203.0.113.9", "a.test", 3, 0, end))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w1}}); err != nil {
		t.Fatal(err)
	}
	w2 := window(end.Add(5*time.Minute), bucket(7, "203.0.113.9", "a.test", 1, 0, end))
	// 重发 w1，并带上新的 w2（节点重启后批次边界变了）。
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w1, w2}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT conns FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'a.test'`, server); n != 4 {
		t.Fatalf("w1 的 3 次只算一回，加 w2 的 1 次共 4，得 %d", n)
	}
}

// 归档日：跨零点窗口算后一天，恰好在零点结束的算前一天。
func TestIngestAccessDayAttributionPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	midnight := e.now.Truncate(24 * time.Hour)
	if midnight.After(e.now.Add(-time.Hour)) { // 保证窗口在“现在”之前
		midnight = midnight.Add(-24 * time.Hour)
	}
	ending := window(midnight, bucket(7, "203.0.113.9", "end.test", 1, 0, midnight))
	crossing := window(midnight.Add(3*time.Minute), bucket(7, "203.0.113.9", "cross.test", 1, 0, midnight))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{ending, crossing}}); err != nil {
		t.Fatal(err)
	}
	var d1, d2 string
	_ = e.row(ctx, `SELECT day::text FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'end.test'`, server).Scan(&d1)
	_ = e.row(ctx, `SELECT day::text FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'cross.test'`, server).Scan(&d2)
	if d1 != midnight.Add(-time.Hour).Format(time.DateOnly) || d2 != midnight.Format(time.DateOnly) {
		t.Fatalf("归档日不对：end=%s cross=%s", d1, d2)
	}
}

// 无效桶被跳过并计数，其余照常入账；能修的（失败数超过连接数、首末颠倒）修正而不丢。
func TestIngestAccessSkipsInvalidBucketsAndRepairsFixableOnesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	bad := []Bucket{
		{NodeUID: 0, Src: netip.MustParseAddr("203.0.113.9"), Dst: "x.test", Port: 1, Network: "tcp", Conns: 1, First: end, Last: end},
		{NodeUID: 7, Dst: "x.test", Port: 1, Network: "tcp", Conns: 1, First: end, Last: end}, // 来源无效
		{NodeUID: 7, Src: netip.MustParseAddr("203.0.113.9"), Dst: "x.test", Port: 1, Network: "tcp", Conns: 0, First: end, Last: end},
		{NodeUID: 7, Src: netip.MustParseAddr("203.0.113.9"), Dst: "x.test", Port: 1, Network: "icmp", Conns: 1, First: end, Last: end},
		{NodeUID: 7, Src: netip.MustParseAddr("203.0.113.9"), Dst: "", Port: 1, Network: "tcp", Conns: 1, First: end, Last: end},
	}
	fixable := Bucket{NodeUID: 7, Src: netip.MustParseAddr("::ffff:203.0.113.10"), Inbound: "in-1", Dst: "fix.test", Port: 80, Network: "udp",
		Conns: 2, Fail: 9, First: end, Last: end.Add(-time.Minute)}
	core, logs := observer.New(zap.InfoLevel)
	skipped, err := e.svc.IngestAccess(plog.With(ctx, zap.New(core)), server, Report{Windows: []Window{window(end, append(bad, fixable)...)}})
	if err != nil || skipped != len(bad) {
		t.Fatalf("skipped=%d err=%v", skipped, err)
	}
	// 每个坏桶单独判出它的原因；日志只带第一个坏桶的原因、入站与网络，不带账号、来源与目标
	for i, want := range []string{skipUID, skipSrc, skipConns, skipNetwork, skipDst} {
		if _, why := cleanBucket(bad[i], "2026-12-28"); why != want {
			t.Errorf("坏桶 %d 的原因 = %q，期望 %q", i, why, want)
		}
	}
	if _, why := cleanBucket(fixable, "2026-12-28"); why != "" {
		t.Errorf("能修的桶判成不合规：%q", why)
	}
	got := logs.FilterMessage("访问留证跳过的桶").All()
	if len(got) != 1 {
		t.Fatalf("「访问留证跳过的桶」记了 %d 行，期望 1", len(got))
	}
	f := got[0].ContextMap()
	if f["skipped"] != int64(len(bad)) || f["reason"] != skipUID || f["network"] != "tcp" || len(f) != 4 {
		t.Fatalf("日志字段 = %v", f)
	}
	var fail int64
	var src string
	var firstBeforeLast bool
	if err := e.row(ctx, `SELECT fail, host(src), first_at <= last_at FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'fix.test'`, server).Scan(&fail, &src, &firstBeforeLast); err != nil {
		t.Fatal(err)
	}
	if fail != 2 || src != "203.0.113.10" || !firstBeforeLast {
		t.Fatalf("修正后的值不对：fail=%d src=%s ordered=%v", fail, src, firstBeforeLast)
	}
}

// 带 zone 的 IPv6 来源（经节点的链路本地地址连进来）与存不下的首末时间，都曾让整份上报的事务失败、节点无限重发：
// zone 去掉后照常入账；时间越界的那个桶按不合规跳过，同一份里别的桶不受连累。
func TestIngestAccessSurvivesZonedSourceAndOutOfRangeTimesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	zoned := bucket(7, "fe80::1%eth0", "zone.test", 1, 0, end)
	farFuture := bucket(7, "203.0.113.9", "year.test", 1, 0, end)
	farFuture.Last = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	ok := bucket(7, "203.0.113.9", "ok.test", 1, 0, end)
	skipped, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, zoned, farFuture, ok)}})
	if err != nil || skipped != 1 {
		t.Fatalf("应入账并只跳过时间越界的那一个桶：skipped=%d err=%v", skipped, err)
	}
	var src string
	if err := e.row(ctx, `SELECT host(src) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'zone.test'`, server).Scan(&src); err != nil {
		t.Fatal(err)
	}
	if src != "fe80::1" {
		t.Fatalf("来源应去掉 zone 存成 fe80::1，得 %q", src)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst IN ('ok.test', 'year.test')`, server); n != 1 {
		t.Fatalf("ok.test 应入账、year.test 应跳过，得 %d 行", n)
	}
}

// 一个窗口带很多条缺口：一条语句写完，同原因合并，种类封顶。
func TestIngestAccessCapsGapsPerWindowPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	w := window(end, bucket(7, "203.0.113.9", "a.test", 1, 0, end))
	for i := 0; i < 300; i++ {
		w.Gaps = append(w.Gaps, Gap{Reason: fmt.Sprintf("reason-%03d", i), Lost: 1}, Gap{Reason: "queue_full", Lost: 2})
	}
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_gaps WHERE server_id = ?`, server); n != maxGapsPerWindow+1 {
		t.Fatalf("缺口行应封顶在 %d，得 %d", maxGapsPerWindow+1, n)
	}
	if n := e.count(t, ctx, `SELECT lost FROM access_gaps WHERE server_id = ? AND reason = 'queue_full'`, server); n != 600 {
		t.Fatalf("同原因的丢失数应合并成 600，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT sum(lost) FROM access_gaps WHERE server_id = ?`, server); n != 900 {
		t.Fatalf("丢失数合计应为 900（一条不少），得 %d", n)
	}
}

// 文本里带空字节（目标域名是用户可控的）：整份照常入账，空字节存成可见的 \x00，
// 与不带空字节的同名目标分成两行；入口名、缺口原因同样处理。曾经因 jsonb 拒收 \u0000 让整台服务器的留证卡住。
func TestIngestAccessEscapesNULBytesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	nul := bucket(7, "203.0.113.9", "ab\x00.test", 1, 0, end)
	nul.Inbound = "in\x00x"
	w := window(end, nul, bucket(7, "203.0.113.9", "ab.test", 1, 0, end))
	w.Gaps = []Gap{{Reason: "q\x00", Lost: 1}}
	skipped, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w}})
	if err != nil || skipped != 0 {
		t.Fatalf("IngestAccess: skipped=%d err=%v", skipped, err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_daily d JOIN access_origins o ON o.id = d.origin_id
		WHERE o.server_id = ? AND ((d.dst = 'ab\x00.test' AND o.inbound = 'in\x00x') OR (d.dst = 'ab.test' AND o.inbound = 'in-1'))`, server); n != 2 {
		t.Fatalf("应有两行（转义后的目标与入口名、原目标各一），得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_gaps WHERE server_id = ? AND reason = 'q\x00'`, server); n != 1 {
		t.Fatalf("缺口原因应存成转义，得 %d", n)
	}
}

// 整份不合规：窗口时间不对、太多桶或太多窗口，一律拒收且什么都不写（太旧的窗口只丢它自己，见下一个用例）。
func TestIngestAccessRejectsInvalidReportsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	ok := bucket(7, "203.0.113.9", "a.test", 1, 0, end)
	tooMany := make([]Bucket, MaxBuckets+1)
	for i := range tooMany {
		tooMany[i] = ok
	}
	windows := make([]Window, MaxWindows+1)
	for i := range windows {
		windows[i] = window(end.Add(time.Duration(i)*time.Second), ok)
	}
	cases := map[string]Report{
		"结束不晚于开始": {Windows: []Window{{Start: end, End: end, Buckets: []Bucket{ok}}}},
		"窗口过长":    {Windows: []Window{{Start: end.Add(-3 * time.Hour), End: end, Buckets: []Bucket{ok}}}},
		"来自未来":    {Windows: []Window{window(e.now.Add(time.Hour), ok)}},
		"桶太多":     {Windows: []Window{window(end, tooMany...)}},
		"窗口太多":    {Windows: windows},
	}
	for name, r := range cases {
		if _, err := e.svc.IngestAccess(ctx, server, r); !errors.Is(err, ErrReportInvalid) {
			t.Errorf("%s：应拒收，得 %v", name, err)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_windows WHERE server_id = ?`, server); n != 0 {
		t.Fatalf("拒收的报告不该写任何窗口，得 %d", n)
	}
}

// 节点积压了旧窗口：超过窗口登记保留期的那个丢掉，同一份里新的照收（原来整份拒收，新窗口被一起拒掉）。
func TestIngestAccessDropsOnlyStaleWindowsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	staleEnd := e.now.Add(-(WindowRetentionDays*24 + 1) * time.Hour)
	freshEnd := e.now.Add(-10 * time.Minute)
	r := Report{Windows: []Window{
		window(staleEnd, bucket(7, "203.0.113.9", "stale.test", 1, 0, staleEnd)),
		window(freshEnd, bucket(7, "203.0.113.9", "fresh.test", 2, 0, freshEnd)),
	}}
	if _, err := e.svc.IngestAccess(ctx, server, r); err != nil {
		t.Fatalf("带旧窗口的报告应照收新窗口：%v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_windows WHERE server_id = ?`, server); n != 1 {
		t.Fatalf("只该登记新窗口，得 %d 个", n)
	}
	for dst, want := range map[string]int64{"stale.test": 0, "fresh.test": 2} {
		got := e.count(t, ctx, `SELECT coalesce(sum(conns), 0) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = '`+dst+`'`, server)
		if got != want {
			t.Fatalf("%s 的连接数得 %d，期望 %d", dst, got, want)
		}
	}
}

// 只带 stats 的报告（没有窗口）更新健康数，不写别的。
func TestIngestAccessStatsOnlyPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	if _, err := e.svc.IngestAccess(ctx, server, Report{Stats: &Stats{Queued: 5, WriteErrors: 1, PendingBuckets: -3}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT write_errors FROM access_status WHERE server_id = ?`, server); n != 1 {
		t.Fatalf("write_errors = %d", n)
	}
	if n := e.count(t, ctx, `SELECT pending_buckets FROM access_status WHERE server_id = ?`, server); n != 0 {
		t.Fatalf("负数的暂存桶数应封到 0，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_windows WHERE server_id = ?`, server); n != 0 {
		t.Fatalf("不该有窗口，得 %d", n)
	}
}

// 活跃分钟：同键的桶合并成一行，只留有过连接的分钟（两个桶各占 2 分钟，共 4 分钟），重发同一窗口不改变它。
func TestIngestAccessKeepsActiveMinutesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	w1 := window(end, bucket(7, "203.0.113.9", "example.com", 3, 0, end))
	w2 := window(end.Add(5*time.Minute), bucket(7, "203.0.113.9", "example.com", 2, 0, end.Add(5*time.Minute)))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w1, w2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w1}}); err != nil {
		t.Fatal(err)
	}
	var list []byte
	if err := e.row(ctx, `SELECT minutes FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`, server).Scan(&list); err != nil {
		t.Fatal(err)
	}
	spans := SpansFromMinutes(list)
	n := 0
	for _, s := range spans {
		n += s.To - s.From + 1
	}
	if n != 4 || len(spans) != 2 {
		t.Fatalf("应有 2 段共 4 分钟，得 %v", spans)
	}

	// 另一份上报里的窗口与已入账的分钟有重叠：库里取并集，重叠的那一分钟不重复，列表仍然升序。
	w3 := window(end.Add(time.Minute), bucket(7, "203.0.113.9", "example.com", 1, 0, end.Add(time.Minute)))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w3}}); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT minutes FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`, server).Scan(&list); err != nil {
		t.Fatal(err)
	}
	spans = SpansFromMinutes(list)
	if len(list) != 10 || len(spans) != 2 || spans[0].To-spans[0].From != 2 {
		t.Fatalf("并集应是 5 分钟、两段（前一段 3 分钟），得 %v（%d 字节）", spans, len(list))
	}
}
