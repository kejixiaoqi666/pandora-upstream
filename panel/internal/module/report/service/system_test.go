package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
)

func saveOffsitePaths() []string {
	return offsiteConfigPaths
}

func TestProbeBackupUnreadable(t *testing.T) {
	orig := saveOffsitePaths()
	offsiteConfigPaths = nil
	t.Cleanup(func() { offsiteConfigPaths = orig })

	e := newTestEnv()
	missing := filepath.Join(t.TempDir(), "no-such-backup-dir")
	e.svc.opt.BackupDir = missing

	st := e.svc.probeBackup(testNow)
	if st.Readable || !strings.Contains(st.Message, missing) {
		t.Fatalf("probeBackup unreadable dir: %+v", st)
	}

	e.svc.opt.BackupDir = ""
	st = e.svc.probeBackup(testNow)
	if st.Readable || !strings.Contains(st.Message, "backup.dir") {
		t.Fatalf("empty BackupDir: %+v", st)
	}
}

func TestProbeBackupLatestNeedsChecksumAndSeal(t *testing.T) {
	orig := saveOffsitePaths()
	offsiteConfigPaths = nil
	t.Cleanup(func() { offsiteConfigPaths = orig })

	dir := t.TempDir()
	e := newTestEnv()
	e.svc.opt.BackupDir = dir

	writeDump := func(name string, body string, mod time.Time) int64 {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
		return int64(len(body))
	}
	touch := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t2h := testNow.Add(-2 * time.Hour)
	t1h := testNow.Add(-1 * time.Hour)
	t3h := testNow.Add(-3 * time.Hour)

	szA := writeDump("a.dump.age", "aaa", t2h)
	touch("a.dump.age.sha256")
	touch("a.dump.age.seal")
	szB := writeDump("b.dump.age", "bb", t1h)
	touch("b.dump.age.sha256")
	szC := writeDump("c.dump.age", "c", t3h)

	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := e.svc.probeBackup(testNow)
	if st.Count != 3 || st.Latest == nil || st.Latest.Name != "a.dump.age" {
		t.Fatalf("Latest: %+v", st.Latest)
	}
	if st.LatestAgeHours == nil || *st.LatestAgeHours != 2 {
		t.Fatalf("LatestAgeHours=%v want 2", st.LatestAgeHours)
	}
	if st.Stale {
		t.Fatal("expected fresh backup")
	}
	if st.MissingChecksum == nil || *st.MissingChecksum != 1 {
		t.Fatalf("MissingChecksum=%v want 1", st.MissingChecksum)
	}
	if st.MissingSeal == nil || *st.MissingSeal != 2 {
		t.Fatalf("MissingSeal=%v want 2", st.MissingSeal)
	}
	if st.TotalBytes != szA+szB+szC {
		t.Fatalf("TotalBytes=%d want %d", st.TotalBytes, szA+szB+szC)
	}
	if len(st.Recent) != 3 || st.Recent[0].Name != "b.dump.age" || st.Recent[1].Name != "a.dump.age" || st.Recent[2].Name != "c.dump.age" {
		t.Fatalf("Recent order: %+v", st.Recent)
	}
	if st.OffsiteConfigured {
		t.Fatal("offsite should be false")
	}

	// 备份目录里的 backup-webdav.json 不算：上传工具只读固定位置（offsiteConfigPaths）
	if err := os.WriteFile(filepath.Join(dir, "backup-webdav.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	st = e.svc.probeBackup(testNow)
	if st.OffsiteConfigured {
		t.Fatal("a backup-webdav.json inside the backup dir must not count as offsite configured")
	}

	etc := t.TempDir()
	offsiteConfigPaths = []string{filepath.Join(etc, "backup-webdav.json")}
	if err := os.WriteFile(offsiteConfigPaths[0], []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	st = e.svc.probeBackup(testNow)
	if !st.OffsiteConfigured {
		t.Fatal("offsite should be true")
	}
}

// 异地备份配置的固定位置与 pandora backup webdav-upload 的缺省一致；读不到备份目录时提示新服务名。
func TestOffsiteConfigPathAndServiceName(t *testing.T) {
	if len(offsiteConfigPaths) != 2 || offsiteConfigPaths[0] != "/etc/pandora/backup-webdav.json" || offsiteConfigPaths[1] != "/etc/pandora/backup-offsite.env" {
		t.Fatalf("offsiteConfigPaths=%v", offsiteConfigPaths)
	}
	e := newTestEnv()
	e.svc.opt.BackupDir = filepath.Join(t.TempDir(), "no-such-backup-dir")
	st := e.svc.probeBackup(testNow)
	if !strings.Contains(st.Message, "systemctl status pandora-backup.service") {
		t.Fatalf("message=%q", st.Message)
	}
}

func TestProbeBackupStale(t *testing.T) {
	orig := saveOffsitePaths()
	offsiteConfigPaths = nil
	t.Cleanup(func() { offsiteConfigPaths = orig })

	dir := t.TempDir()
	e := newTestEnv()
	e.svc.opt.BackupDir = dir

	mod := testNow.Add(-210 * time.Minute) // 每小时一次：3.5 小时没有新的就算旧（门槛放到 4 小时或按每天一次的 48 小时都不算）
	name := "old.dump.age"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, suf := range []string{".sha256", ".seal"} {
		if err := os.WriteFile(filepath.Join(dir, name+suf), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, name), mod, mod); err != nil {
		t.Fatal(err)
	}

	st := e.svc.probeBackup(testNow)
	if !st.Stale {
		t.Fatal("expected stale")
	}

	dir2 := t.TempDir()
	e.svc.opt.BackupDir = dir2
	if err := os.WriteFile(filepath.Join(dir2, "incomplete.dump.age"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st = e.svc.probeBackup(testNow)
	if !st.Stale || st.Latest != nil || st.LatestAgeHours != nil {
		t.Fatalf("no complete backup: Latest=%v Stale=%v Age=%v", st.Latest, st.Stale, st.LatestAgeHours)
	}
}

func setupSystemStatusOK(t *testing.T) (*testEnv, string) {
	orig := saveOffsitePaths()
	offsiteConfigPaths = nil
	t.Cleanup(func() { offsiteConfigPaths = orig })

	dir := t.TempDir()
	e := newTestEnv()
	e.svc.opt.BackupDir = dir

	mod := testNow.Add(-1 * time.Hour)
	name := "ok.dump.age"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, suf := range []string{".sha256", ".seal"} {
		if err := os.WriteFile(filepath.Join(dir, name+suf), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, name), mod, mod); err != nil {
		t.Fatal(err)
	}
	offsiteConfigPaths = []string{filepath.Join(dir, "backup-webdav.json")}
	if err := os.WriteFile(offsiteConfigPaths[0], []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	e.store.dbStats.SizeBytes = 100
	e.store.dbStats.Connections = 3
	e.store.dbStats.MaxConnections = 100
	e.ports.nodeCounts = nodesvc.ReportNodeCounts{Total: 2, Online: 2}
	e.ports.configLagging = 0
	e.ports.stuck = 0
	e.ports.channels = map[string]notifysvc.ChannelDeliveryCounts{
		"email":    {Queued: 1},
		"telegram": {},
	}
	return e, dir
}

func componentByKey(comps []Component, key string) Component {
	for _, c := range comps {
		if c.Key == key {
			return c
		}
	}
	return Component{}
}

func TestSystemStatusAllOK(t *testing.T) {
	e, _ := setupSystemStatusOK(t)
	ctx := context.Background()

	out, err := e.svc.SystemStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"postgres", "redis", "node_fabric", "payment_callbacks", "payment_channels", "mail", "telegram", "sse", "backup", "disk", "jobs", "task_queues", "subscription_pull", "tls_certs", "node_access", "geo_db", "business_activity"}
	if len(out.Components) != len(wantKeys) {
		t.Fatalf("components len=%d", len(out.Components))
	}
	for i, k := range wantKeys {
		if out.Components[i].Key != k {
			t.Fatalf("component[%d]=%q want %q", i, out.Components[i].Key, k)
		}
	}
	if componentByKey(out.Components, "sse").State != StateUnknown {
		t.Fatal("sse should be unknown when streams not wired")
	}
	if componentByKey(out.Components, "sse").Message != "实时推送未启用" {
		t.Fatalf("sse message %q", componentByKey(out.Components, "sse").Message)
	}
	for _, k := range []string{"postgres", "redis", "node_fabric", "payment_callbacks", "mail", "telegram", "backup"} {
		if componentByKey(out.Components, k).State != StateOK {
			t.Fatalf("%s state=%q want ok", k, componentByKey(out.Components, k).State)
		}
	}
	if out.State != StateOK {
		t.Fatalf("State=%q want ok", out.State)
	}
	pg := componentByKey(out.Components, "postgres")
	if pg.Metrics["size_bytes"] != int64(100) {
		t.Fatalf("size_bytes=%v", pg.Metrics["size_bytes"])
	}
	if out.Database == nil {
		t.Fatal("Database should be set")
	}
}

func TestSystemStatusDegrades(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(e *testEnv, dir string)
		checkKey   string
		checkState string
		wantState  string
		post       func(t *testing.T, out SystemStatus)
	}{
		{
			name: "postgres down",
			mutate: func(e *testEnv, _ string) {
				e.store.errFor["Ping"] = errBoom
			},
			checkKey: "postgres", checkState: StateDown, wantState: "degraded",
		},
		{
			name: "postgres warn stats",
			mutate: func(e *testEnv, _ string) {
				e.store.errFor["DatabaseStats"] = errBoom
			},
			checkKey: "postgres", checkState: StateWarn, wantState: "degraded",
			post: func(t *testing.T, out SystemStatus) {
				if out.Database != nil || out.DatabaseError == "" {
					t.Fatalf("Database=%v DatabaseError=%q", out.Database, out.DatabaseError)
				}
			},
		},
		{
			name: "redis down",
			mutate: func(e *testEnv, _ string) {
				e.redis.err = errBoom
			},
			checkKey: "redis", checkState: StateDown, wantState: "degraded",
		},
		{
			name: "node_fabric warn",
			mutate: func(e *testEnv, _ string) {
				e.ports.nodeCounts.Online = 1
			},
			checkKey: "node_fabric", checkState: StateWarn, wantState: "degraded",
		},
		{
			name: "node_fabric unknown",
			mutate: func(e *testEnv, _ string) {
				e.ports.errFor["ConfigLaggingCount"] = errBoom
			},
			checkKey: "node_fabric", checkState: StateUnknown, wantState: StateOK,
		},
		{
			name: "payment_callbacks warn",
			mutate: func(e *testEnv, _ string) {
				e.ports.stuck = 2
			},
			checkKey: "payment_callbacks", checkState: StateWarn, wantState: "degraded",
		},
		{
			name: "mail warn",
			mutate: func(e *testEnv, _ string) {
				e.ports.channels["email"] = notifysvc.ChannelDeliveryCounts{Retrying: 1}
			},
			checkKey: "mail", checkState: StateWarn, wantState: "degraded",
		},
		{
			name: "mail telegram unknown",
			mutate: func(e *testEnv, _ string) {
				e.ports.errFor["DeliveryCountsByChannel"] = errBoom
			},
			checkKey: "mail", checkState: StateUnknown, wantState: StateOK,
			post: func(t *testing.T, out SystemStatus) {
				if componentByKey(out.Components, "telegram").State != StateUnknown {
					t.Fatal("telegram should be unknown")
				}
			},
		},
		{
			// 异地是可选的：没配不算问题
			name: "backup ok without offsite",
			mutate: func(e *testEnv, dir string) {
				_ = os.Remove(filepath.Join(dir, "backup-webdav.json"))
			},
			checkKey: "backup", checkState: StateOK, wantState: "ok",
		},
		{
			name: "backup warn offsite failing",
			mutate: func(e *testEnv, dir string) {
				old := testNow.AddDate(0, 0, -10)
				_ = os.Chtimes(filepath.Join(dir, "backup-webdav.json"), old, old)
			},
			checkKey: "backup", checkState: StateWarn, wantState: "degraded",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := setupSystemStatusOK(t)
			tc.mutate(e, dir)
			out, err := e.svc.SystemStatus(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			c := componentByKey(out.Components, tc.checkKey)
			if c.State != tc.checkState {
				t.Fatalf("%s state=%q want %q", tc.checkKey, c.State, tc.checkState)
			}
			if out.State != tc.wantState {
				t.Fatalf("State=%q want %q", out.State, tc.wantState)
			}
			if tc.post != nil {
				tc.post(t, out)
			}
		})
	}
}

func TestSystemStatusChannelsEmptyOK(t *testing.T) {
	e, _ := setupSystemStatusOK(t)
	// 没有投递记录时，GROUP BY 结果为空 map
	e.ports.channels = map[string]notifysvc.ChannelDeliveryCounts{}

	out, err := e.svc.SystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, ch := range []string{"mail", "telegram"} {
		c := componentByKey(out.Components, ch)
		if c.State != StateOK {
			t.Fatalf("%s state=%q want %q", ch, c.State, StateOK)
		}
		if c.Metrics["queued"] != int64(0) || c.Metrics["retrying"] != int64(0) || c.Metrics["failed_total"] != int64(0) {
			t.Fatalf("%s metrics mismatch: %+v", ch, c.Metrics)
		}
	}
}

type fakeStreamCounter struct {
	n    int
	down bool
}

func (f fakeStreamCounter) Count() int { return f.n }
func (f fakeStreamCounter) Live() bool { return !f.down }

func TestSystemStatusSSEWithStreams(t *testing.T) {
	e, _ := setupSystemStatusOK(t)
	e.svc.UseStreams(fakeStreamCounter{n: 7})

	out, err := e.svc.SystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sse := componentByKey(out.Components, "sse")
	if sse.State != StateOK {
		t.Fatalf("state %q", sse.State)
	}
	if sse.Metrics["connections"] != 7 {
		t.Fatalf("connections %v", sse.Metrics["connections"])
	}
	if sse.Message != "" {
		t.Fatalf("message %q", sse.Message)
	}
}

func TestSystemStatusSSESubscriptionDown(t *testing.T) {
	e, _ := setupSystemStatusOK(t)
	e.svc.UseStreams(fakeStreamCounter{n: 0, down: true})

	out, err := e.svc.SystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sse := componentByKey(out.Components, "sse"); sse.State != StateWarn {
		t.Fatalf("state %q", sse.State)
	}
}

type fakeFallbacks struct {
	limitN, pubN   int64
	limitAt, pubAt time.Time
}

func (f fakeFallbacks) RateLimitFallbacks() (int64, time.Time) { return f.limitN, f.limitAt }
func (f fakeFallbacks) PublishFailures() (int64, time.Time)    { return f.pubN, f.pubAt }

// 近 10 分钟内有降级：正常的一项改 warn 并写明累计次数；更早的只是历史，不告警；down 保持 down。
func TestSystemStatusMarksRecentFallbacks(t *testing.T) {
	e, _ := setupSystemStatusOK(t)
	e.svc.UseStreams(fakeStreamCounter{n: 3})
	e.svc.deps.Fallbacks = fakeFallbacks{
		limitN: 3, limitAt: testNow.Add(-time.Minute),
		pubN: 2, pubAt: testNow.Add(-fallbackWindow - time.Second),
	}

	out, err := e.svc.SystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rc := componentByKey(out.Components, "redis")
	if rc.State != StateWarn || rc.Message != "近 10 分钟内Redis 不可用，限流降级放行过，本进程累计 3 次" {
		t.Fatalf("redis %q %q", rc.State, rc.Message)
	}
	if out.State != "degraded" {
		t.Fatalf("整体 %q", out.State)
	}
	if sse := componentByKey(out.Components, "sse"); sse.State != StateOK || sse.Message != "" {
		t.Fatalf("超过窗口的推送失败不该告警：%q %q", sse.State, sse.Message)
	}

	e2, _ := setupSystemStatusOK(t)
	e2.svc.UseStreams(fakeStreamCounter{n: 0, down: true})
	e2.redis.err = errors.New("dial tcp: connection refused")
	e2.svc.deps.Fallbacks = fakeFallbacks{limitN: 1, limitAt: testNow, pubN: 4, pubAt: testNow}
	out, err = e2.svc.SystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rc := componentByKey(out.Components, "redis"); rc.State != StateDown || rc.Message != "Redis 不可达；近 10 分钟内Redis 不可用，限流降级放行过，本进程累计 1 次" {
		t.Fatalf("redis %q %q", rc.State, rc.Message)
	}
	if sse := componentByKey(out.Components, "sse"); sse.State != StateWarn || sse.Message != "实时广播订阅中断，正在重连；近 10 分钟内实时推送没发出去过（Redis 不可用），本进程累计 4 次" {
		t.Fatalf("sse %q %q", sse.State, sse.Message)
	}
}

// 异地备份：没配是正常状态，有没有旧的上传记录都不报；配了以后从「配上」与「上次传成」里较晚的那个算起，
// 超过 3 天没有新的一次传成才报，有失败记录说「没传成」，没有说「停了」。
func TestProbeOffsite(t *testing.T) {
	orig := saveOffsitePaths()
	t.Cleanup(func() { offsiteConfigPaths = orig })
	days := func(n int) time.Time { return testNow.AddDate(0, 0, -n) }
	cases := []struct {
		name               string
		configured, ok, ko *time.Time
		want               string // 空 = 没问题
	}{
		{name: "没配", want: ""},
		{name: "没配、以前传成过", ok: ptr(days(30)), want: ""},
		{name: "没配、以前失败过", ko: ptr(days(1)), want: ""},
		{name: "配了、昨天传成", configured: ptr(days(10)), ok: ptr(days(1)), want: ""},
		{name: "刚配上、还没传过", configured: ptr(days(1)), want: ""},
		{name: "配了、5 天没传成、一直失败", configured: ptr(days(10)), ok: ptr(days(5)), ko: ptr(days(1)), want: "连续 5 天没传成"},
		{name: "配了、5 天没上传、也没失败记录", configured: ptr(days(10)), ok: ptr(days(5)), want: "异地备份停了"},
		{name: "配了 4 天、从没成功", configured: ptr(days(4)), ko: ptr(days(1)), want: "还没有成功过"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			offsiteConfigPaths = []string{filepath.Join(dir, "etc-backup-webdav.json")}
			touch := func(path string, at *time.Time) {
				if at == nil {
					return
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, *at, *at); err != nil {
					t.Fatal(err)
				}
			}
			touch(offsiteConfigPaths[0], c.configured)
			touch(filepath.Join(dir, offsiteOKMarker), c.ok)
			touch(filepath.Join(dir, offsiteFailedMarker), c.ko)
			var st BackupStatus
			probeOffsite(&st, dir, testNow)
			if st.OffsiteConfigured != (c.configured != nil) {
				t.Fatalf("OffsiteConfigured=%v", st.OffsiteConfigured)
			}
			if (c.want == "") != (st.OffsiteProblem == "") || !strings.Contains(st.OffsiteProblem, c.want) {
				t.Fatalf("OffsiteProblem=%q，想要含 %q", st.OffsiteProblem, c.want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// 归档突然变大：最新一份比上一份大三成以上、且涨了至少 8 MB 才报；空间不足的标记只在比最新一份新时算。
func TestProbeBackupSizeJumpAndSpaceShort(t *testing.T) {
	orig := saveOffsitePaths()
	offsiteConfigPaths = nil
	t.Cleanup(func() { offsiteConfigPaths = orig })
	const mb = int64(1_000_000)
	cases := []struct {
		name         string
		prev, latest int64
		markerAgo    time.Duration // .space-short 是多久以前；0 = 没有
		fullShort    bool          // 有没有 .full-space-short
		jump, short  bool
	}{
		{"涨 31%", 100 * mb, 131 * mb, 0, false, true, false},
		{"涨 29% 不报", 100 * mb, 129 * mb, 0, false, false, false},
		{"涨了三成但不到 8 MB 不报", 10 * mb, 15 * mb, 0, false, false, false},
		{"变小不报", 500 * mb, 40 * mb, 0, false, false, false},
		{"标记比最新一份旧：这之后已备份成功", 100 * mb, 100 * mb, 3 * time.Hour, false, false, false},
		{"标记比最新一份新：空间不足没开始", 100 * mb, 100 * mb, 30 * time.Minute, false, false, true},
		{"核心备份做成了、全量没空间：只说全量", 100 * mb, 100 * mb, 0, true, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			e := newTestEnv()
			e.svc.opt.BackupDir = dir
			put := func(name string, size int64, at time.Time) {
				p := filepath.Join(dir, name)
				for _, f := range []string{p, p + ".sha256", p + ".seal"} {
					if err := os.WriteFile(f, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Truncate(p, size); err != nil {
					t.Fatal(err)
				}
				_ = os.Chtimes(p, at, at)
			}
			put("pandora-postgres-20261128T031700Z.dump.age", c.prev, testNow.Add(-25*time.Hour))
			put("pandora-postgres-20261129T031700Z.dump.age", c.latest, testNow.Add(-time.Hour))
			if c.markerAgo > 0 {
				m := filepath.Join(dir, spaceShortMarker)
				_ = os.WriteFile(m, nil, 0o600)
				at := testNow.Add(-c.markerAgo)
				_ = os.Chtimes(m, at, at)
			}
			if c.fullShort {
				_ = os.WriteFile(filepath.Join(dir, fullSpaceShortMarker), nil, 0o600)
			}
			st := e.svc.probeBackup(testNow)
			if (st.SizeJump != "") != c.jump || (st.SpaceShort != "") != c.short {
				t.Fatalf("SizeJump=%q SpaceShort=%q", st.SizeJump, st.SpaceShort)
			}
			if core := strings.Contains(st.SpaceShort, "最近一次备份没有开始"); core != (c.markerAgo > 0 && c.markerAgo < time.Hour) {
				t.Fatalf("核心备份没开始的说法不对：%q", st.SpaceShort)
			}
			if full := strings.Contains(st.SpaceShort, "全量备份没有做"); full != c.fullShort {
				t.Fatalf("全量没做的说法不对：%q", st.SpaceShort)
			}
			if bk := backupComponent(st); (bk.State == StateWarn) != (c.jump || c.short) {
				t.Fatalf("组件状态 %s", bk.State)
			}
		})
	}
}
