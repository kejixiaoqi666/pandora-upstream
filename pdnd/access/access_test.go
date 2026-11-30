package access

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var epoch = time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(discard{}, nil)) }

// newRec 建一个用假时钟的记录器；没有起 Run，测试里直接调 drain / build / seal（单线程，确定性）。
func newRec(t *testing.T, cfg Config) (*Recorder, *fakeClock, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "access")
	r, err := New(cfg, root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: epoch}
	r.clock = clk.now
	r.winStart = epoch
	return r, clk, root
}

func key(uid int64, host string) Key {
	return Key{UserID: uid, Src: netip.MustParseAddr("203.0.113.7"), Inbound: "in-1", Host: host, Port: 443, Network: "tcp"}
}

// sealNow 把队列里的事件并进桶并封存落盘。
func sealNow(r *Recorder, end time.Time) {
	r.drain()
	r.seal(end)
}

func buildNow(r *Recorder, end time.Time) Window {
	r.drain()
	return r.build(end)
}

func TestNilAndUnknownUserAreNoops(t *testing.T) {
	var r *Recorder
	r.Record(key(1, "a.example"), false) // nil 接收者不 panic
	rec, _, _ := newRec(t, Config{})
	rec.Record(key(0, "a.example"), false)
	rec.Record(key(-5, "a.example"), false)
	if w := buildNow(rec, epoch.Add(time.Minute)); len(w.Records) != 0 || len(w.Gaps) != 0 {
		t.Fatalf("账号未知不该记录: %+v", w)
	}
}

func TestAggregatesSameKey(t *testing.T) {
	r, clk, _ := newRec(t, Config{})
	r.Record(key(7, "a.example"), false)
	clk.advance(30 * time.Second)
	r.Record(key(7, "a.example"), true)
	clk.advance(30 * time.Second)
	r.Record(key(7, "b.example"), false)
	w := buildNow(r, epoch.Add(5*time.Minute))
	if len(w.Records) != 2 {
		t.Fatalf("桶数 %d，想要 2: %+v", len(w.Records), w.Records)
	}
	a := w.Records[0]
	if a.Dst != "a.example" || a.Conns != 2 || a.Fail != 1 || a.First != epoch.UnixMilli() || a.Last != epoch.Add(30*time.Second).UnixMilli() {
		t.Fatalf("a 桶不对: %+v", a)
	}
	if a.UID != 7 || a.Src != "203.0.113.7" || a.In != "in-1" || a.Port != 443 || a.Net != "tcp" || a.Panel != DefaultPanel || a.Kind != "b" {
		t.Fatalf("a 桶字段不对: %+v", a)
	}
	if a.WS != epoch.UnixMilli() || a.WE != epoch.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("窗口时间不对: %+v", a)
	}
}

// 不省略：同一账号 2000 个不同目标全部各自成桶，没有「其他」桶、没有丢弃。
func TestNothingIsMergedOrDropped(t *testing.T) {
	r, _, _ := newRec(t, Config{SealBuckets: MaxSealBuckets, QueueSize: 4096})
	for i := 0; i < 2000; i++ {
		r.Record(key(9, fmt.Sprintf("h%d.example", i)), false)
	}
	w := buildNow(r, epoch.Add(time.Minute))
	if len(w.Records) != 2000 || len(w.Gaps) != 0 {
		t.Fatalf("桶 %d、缺口 %v", len(w.Records), w.Gaps)
	}
	for _, rec := range w.Records {
		if rec.Dst == "*" || rec.Conns != 1 {
			t.Fatalf("出现合并或计数不对: %+v", rec)
		}
	}
}

// 队列满：转发路径不等待，少记的次数写成缺口。
func TestQueueFullBecomesGap(t *testing.T) {
	r, _, _ := newRec(t, Config{QueueSize: 2})
	for i := 0; i < 5; i++ {
		r.Record(key(1, fmt.Sprintf("h%d", i)), false)
	}
	st := r.Stats()
	if st.Queued != 2 || st.LostQueueFull != 3 {
		t.Fatalf("入队 %d、丢 %d", st.Queued, st.LostQueueFull)
	}
	w := buildNow(r, epoch.Add(time.Minute))
	if len(w.Records) != 2 || len(w.Gaps) != 1 || w.Gaps[0] != (Gap{Reason: GapQueueFull, Lost: 3}) {
		t.Fatalf("窗口不对: %+v", w)
	}
	if w2 := buildNow(r, epoch.Add(2*time.Minute)); len(w2.Gaps) != 0 {
		t.Fatalf("缺口计数封存后应清零: %+v", w2.Gaps)
	}
}

// 转发路径绝不等待：没有消费者、队列只有 1，十万次 Record 也在瞬间返回。
func TestRecordNeverBlocks(t *testing.T) {
	r, _, _ := newRec(t, Config{QueueSize: 1})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100000; i++ {
			r.Record(key(1, "a"), false)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Record 阻塞了")
	}
	if st := r.Stats(); st.Queued != 1 || st.LostQueueFull != 99999 {
		t.Fatalf("计数不对: %+v", st)
	}
}

// 内存到阈值提前封存：25 个不同键、阈值 10，一个都不少地落盘，且窗口被切成多段。
func TestEarlySealKeepsEverything(t *testing.T) {
	root := filepath.Join(t.TempDir(), "access")
	r, err := New(Config{SealBuckets: 10}, root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	for i := 0; i < 25; i++ {
		r.Record(key(3, fmt.Sprintf("h%02d", i)), false)
	}
	cancel()
	<-done
	files, _ := filepath.Glob(filepath.Join(root, DefaultPanel, "*"+fileSuffix))
	if len(files) != 1 {
		t.Fatalf("文件 %v", files)
	}
	buckets, windows := 0, 0
	for _, line := range readAll(t, files[0]) {
		switch line["k"] {
		case "b":
			buckets++
		case "w":
			windows++
		}
	}
	if buckets != 25 || windows < 3 {
		t.Fatalf("桶 %d（想要 25）、窗口 %d（想要至少 3）", buckets, windows)
	}
}

// 并发：每一次入队的连接都进了文件，入队数 + 队列满数 = 总次数。
func TestConcurrentRecordAccountsForEveryCall(t *testing.T) {
	root := filepath.Join(t.TempDir(), "access")
	r, err := New(Config{QueueSize: 1024}, root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				r.Record(key(int64(g%4+1), fmt.Sprintf("h%d", i%10)), i%50 == 0)
			}
		}(g)
	}
	wg.Wait()
	cancel()
	<-done
	st := r.Stats()
	if st.Queued+st.LostQueueFull != 8000 {
		t.Fatalf("入队 %d + 队列满 %d != 8000", st.Queued, st.LostQueueFull)
	}
	var conns, lost uint64
	files, _ := filepath.Glob(filepath.Join(root, DefaultPanel, "*"+fileSuffix))
	for _, f := range files {
		for _, line := range readAll(t, f) {
			if line["k"] == "b" {
				conns += uint64(line["conns"].(float64))
			}
			if line["k"] == "g" {
				lost += uint64(line["lost"].(float64))
			}
		}
	}
	if conns != st.Queued || lost != st.LostQueueFull {
		t.Fatalf("文件里连接 %d（入队 %d）、缺口 %d（队列满 %d）", conns, st.Queued, lost, st.LostQueueFull)
	}
}

func TestPanelOf(t *testing.T) {
	cases := []struct{ in, panel, tag string }{
		{"in-1", DefaultPanel, "in-1"},
		{"0a1b2c3d/node-9", "0a1b2c3d", "node-9"},
		{"0A1B2C3D/node-9", DefaultPanel, "0A1B2C3D/node-9"}, // 前缀是小写十六进制
		{"0a1b2c3d/", DefaultPanel, "0a1b2c3d/"},
		{"short/x", DefaultPanel, "short/x"},
	}
	for _, c := range cases {
		if p, tag := PanelOf(c.in); p != c.panel || tag != c.tag {
			t.Errorf("PanelOf(%q) = %q, %q", c.in, p, tag)
		}
	}
}

// readAll 读一个日文件的全部行（多个 gzip 成员连着读）。
func readAll(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("坏行 %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWriteAppendsMembersAndSplitsPanels(t *testing.T) {
	r, _, root := newRec(t, Config{})
	ka := Key{UserID: 1, Src: netip.MustParseAddr("198.51.100.1"), Inbound: "aaaaaaaa/node-1", Host: "x.example", Port: 443, Network: "tcp"}
	kb := Key{UserID: 2, Src: netip.MustParseAddr("198.51.100.2"), Inbound: "bbbbbbbb/node-1", Host: "y.example", Port: 80, Network: "udp"}
	r.Record(ka, false)
	r.Record(kb, true)
	sealNow(r, epoch.Add(5*time.Minute))
	r.Record(ka, false)
	sealNow(r, epoch.Add(10*time.Minute))

	a := readAll(t, filepath.Join(root, "aaaaaaaa", "2026-11-04"+fileSuffix))
	// 每个窗口一行窗口头 + 一行桶，两个窗口共 4 行（两个 gzip 成员连读）
	if len(a) != 4 || a[0]["k"] != "w" || a[1]["k"] != "b" || a[1]["in"] != "node-1" || a[1]["uid"].(float64) != 1 {
		t.Fatalf("aaaaaaaa 文件内容不对: %v", a)
	}
	b := readAll(t, filepath.Join(root, "bbbbbbbb", "2026-11-04"+fileSuffix))
	if len(b) != 2 || b[1]["dst"] != "y.example" || b[1]["fail"].(float64) != 1 || b[1]["net"] != "udp" {
		t.Fatalf("bbbbbbbb 文件内容不对: %v", b)
	}
	for _, line := range a {
		if line["uid"] == float64(2) {
			t.Fatal("别的面板的账号出现在这个面板的目录里")
		}
	}
	if st := r.Stats(); st.WindowsWritten != 3 || st.WriteErrors != 0 {
		t.Fatalf("统计不对: %+v", st)
	}
}

// 缺口写进每个有数据的面板（不带账号信息）；窗口里没有桶时写进所有已有的面板目录。
func TestGapIsWrittenToPanels(t *testing.T) {
	r, _, root := newRec(t, Config{QueueSize: 1})
	ka := Key{UserID: 1, Src: netip.MustParseAddr("198.51.100.1"), Inbound: "aaaaaaaa/n", Host: "x", Port: 1, Network: "tcp"}
	r.Record(ka, false)
	r.Record(ka, false) // 队列只有 1：这条记缺口
	sealNow(r, epoch.Add(time.Minute))
	lines := readAll(t, filepath.Join(root, "aaaaaaaa", "2026-11-04"+fileSuffix))
	if len(lines) != 3 || lines[1]["k"] != "g" || lines[1]["reason"] != GapQueueFull || lines[1]["lost"].(float64) != 1 {
		t.Fatalf("缺口行不对: %v", lines)
	}
	// 只有缺口的窗口：写进已有的面板目录
	r.Record(ka, false)
	r.Record(ka, false)
	r.drain()
	r.buckets = map[Key]*bucket{} // 模拟这个窗口里没有桶，只剩缺口
	r.seal(epoch.Add(2 * time.Minute))
	lines = readAll(t, filepath.Join(root, "aaaaaaaa", "2026-11-04"+fileSuffix))
	if len(lines) != 5 || lines[4]["k"] != "g" {
		t.Fatalf("只有缺口的窗口没写进已有目录: %v", lines)
	}
}

func TestFilePermissions(t *testing.T) {
	r, _, root := newRec(t, Config{})
	r.Record(key(1, "a"), false)
	sealNow(r, epoch.Add(5*time.Minute))
	for _, p := range []string{root, filepath.Join(root, DefaultPanel)} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("目录 %s 权限 %v err=%v", p, fi.Mode().Perm(), err)
		}
	}
	file := filepath.Join(root, DefaultPanel, "2026-11-04"+fileSuffix)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("文件权限 %v err=%v", fi.Mode().Perm(), err)
	}
}

func TestMidnightWindowBelongsToPreviousDay(t *testing.T) {
	r, _, root := newRec(t, Config{})
	r.winStart = time.Date(2026, 11, 4, 23, 55, 0, 0, time.UTC)
	r.Record(key(1, "a"), false)
	sealNow(r, time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC))
	if _, err := os.Stat(filepath.Join(root, DefaultPanel, "2026-11-04"+fileSuffix)); err != nil {
		t.Fatalf("零点结束的窗口应归前一天: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, DefaultPanel, "2026-11-05"+fileSuffix)); err == nil {
		t.Fatal("不该产生后一天的文件")
	}
}

func writeDay(t *testing.T, root, panel, day string, size int) string {
	t.Helper()
	dir := filepath.Join(root, panel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, day+fileSuffix)
	if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestHousekeepSealsAndRetainsByAgeOnly(t *testing.T) {
	r, _, root := newRec(t, Config{RetentionDays: 3, MaxBytes: 1 << 20})
	old := writeDay(t, root, DefaultPanel, "2026-10-20", 10)     // 超过保留期
	edge := writeDay(t, root, DefaultPanel, "2026-11-01", 100)   // 保留期内（11-04 往前 3 天含 11-01）
	yest := writeDay(t, root, DefaultPanel, "2026-11-03", 2<<20) // 昨天：封存；即使总量超过上限也不删
	today := writeDay(t, root, DefaultPanel, "2026-11-04", 100)  // 今天：不动
	r.store.housekeep(epoch)
	if exists(old) || exists(old+sumSuffix) {
		t.Fatal("超过保留期的文件没删")
	}
	if !exists(edge) || !exists(yest) || !exists(today) {
		t.Fatal("保留期内的文件被误删（总量超限不该删已有证据）")
	}
	if exists(today + sumSuffix) {
		t.Fatal("今天的文件不该封存")
	}
	// 摘要是 sha256sum 格式，内容与文件一致
	sum, err := os.ReadFile(yest + sumSuffix)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(yest)
	h := sha256.Sum256(raw)
	if want := hex.EncodeToString(h[:]) + "  2026-11-03" + fileSuffix + "\n"; string(sum) != want {
		t.Fatalf("摘要 %q，想要 %q", sum, want)
	}
	if fi, _ := os.Stat(yest + sumSuffix); fi.Mode().Perm() != 0o600 {
		t.Fatalf("摘要权限 %v", fi.Mode().Perm())
	}
	if r.Stats().PrunedFiles != 1 {
		t.Fatalf("删除计数 %d", r.Stats().PrunedFiles)
	}
	// 封存后不重写摘要：改动文件，摘要不跟着变，篡改才看得出来
	if err := os.WriteFile(yest, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.store.housekeep(epoch)
	if sum2, _ := os.ReadFile(yest + sumSuffix); string(sum2) != string(sum) {
		t.Fatal("已封存的摘要被重写，篡改就看不出来了")
	}
}

// 目录满：写入被拒、窗口留在暂存里、不删已有证据；腾出空间后下一次补写，一条不少。
func TestDiskFullKeepsWindowsPendingThenCatchesUp(t *testing.T) {
	r, _, root := newRec(t, Config{MaxBytes: 1 << 20})
	filler := writeDay(t, root, DefaultPanel, "2026-11-01", 1<<20) // 已经把上限用满
	r.Record(key(1, "a"), false)
	sealNow(r, epoch.Add(time.Minute))
	if !r.store.diskFull.Load() || len(r.backlog) != 1 || r.Stats().PendingBuckets != 1 {
		t.Fatalf("目录满应拒写并暂存: full=%v backlog=%d pending=%d", r.store.diskFull.Load(), len(r.backlog), r.Stats().PendingBuckets)
	}
	if !exists(filler) {
		t.Fatal("目录满不该删已有证据")
	}
	r.Record(key(2, "b"), false)
	sealNow(r, epoch.Add(2*time.Minute))
	if len(r.backlog) != 2 {
		t.Fatalf("第二个窗口也应暂存: %d", len(r.backlog))
	}
	// 运维腾出空间
	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	sealNow(r, epoch.Add(3*time.Minute))
	if len(r.backlog) != 0 || r.store.diskFull.Load() || r.Stats().PendingBuckets != 0 {
		t.Fatalf("腾出空间后应补写完: backlog=%d", len(r.backlog))
	}
	var uids []float64
	for _, line := range readAll(t, filepath.Join(root, DefaultPanel, "2026-11-04"+fileSuffix)) {
		if line["k"] == "b" {
			uids = append(uids, line["uid"].(float64))
		}
	}
	if len(uids) != 2 || uids[0] != 1 || uids[1] != 2 {
		t.Fatalf("补写的顺序或内容不对: %v", uids)
	}
}

// 暂存超过上限：最旧的窗口改记缺口（连接次数照实写），不静默。
func TestPendingOverflowBecomesGap(t *testing.T) {
	r, _, root := newRec(t, Config{MaxBytes: 1 << 20, MaxPendingBuckets: 2})
	writeDay(t, root, DefaultPanel, "2026-11-01", 1<<20)
	for i := 1; i <= 3; i++ {
		r.Record(key(int64(i), "a"), false)
		r.Record(key(int64(i), "a"), false)
		sealNow(r, epoch.Add(time.Duration(i)*time.Minute))
	}
	// 三个窗口各 1 个桶、2 次连接；暂存上限 2 个桶 → 最旧的窗口改记缺口
	if len(r.backlog) != 3 || len(r.backlog[0].Records) != 0 || len(r.backlog[0].Gaps) != 1 {
		t.Fatalf("最旧窗口应改记缺口: %+v", r.backlog[0])
	}
	if g := r.backlog[0].Gaps[0]; g.Reason != GapDiskFull || g.Lost != 2 {
		t.Fatalf("缺口不对: %+v", g)
	}
	if st := r.Stats(); st.LostDisk != 2 || st.PendingBuckets != 2 {
		t.Fatalf("统计不对: %+v", st)
	}
}

func TestRunWritesFinalWindowOnCancel(t *testing.T) {
	root := filepath.Join(t.TempDir(), "access")
	r, err := New(Config{}, root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	r.Record(key(5, "z.example"), false)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run 没有在 ctx 结束后退出")
	}
	files, _ := filepath.Glob(filepath.Join(root, DefaultPanel, "*"+fileSuffix))
	if len(files) != 1 {
		t.Fatalf("文件 %v", files)
	}
	lines := readAll(t, files[0])
	if len(lines) != 2 || lines[1]["dst"] != "z.example" {
		t.Fatalf("最后一个窗口没写出来: %v", lines)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	if c, err := LoadConfig(filepath.Join(dir, "none.json")); err != nil || c.Enabled {
		t.Fatalf("文件不存在应是关闭的缺省: %+v %v", c, err)
	}
	write := func(s string) string {
		p := filepath.Join(dir, "access.json")
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := LoadConfig(write(`{"enabled":true}`))
	if err != nil || !c.Enabled || c.window() != DefaultWindow || c.RetentionDays != DefaultRetentionDays ||
		c.MaxBytes != DefaultMaxBytes || c.SealBuckets != DefaultSealBuckets || c.QueueSize != DefaultQueueSize || c.MaxPendingBuckets != DefaultMaxPending {
		t.Fatalf("缺省值不对: %+v %v", c, err)
	}
	for _, bad := range []string{
		`{`, `{"window_seconds":10}`, `{"window_seconds":99999}`, `{"retention_days":-1}`, `{"retention_days":999}`,
		`{"max_bytes":100}`, `{"seal_buckets":-1}`, `{"queue_size":-1}`, `{"max_pending_buckets":-1}`,
	} {
		if _, err := LoadConfig(write(bad)); err == nil {
			t.Errorf("坏配置 %s 应报错", bad)
		}
	}
}

// BenchmarkRecord 量转发路径上的开销：有聚合协程在消费时，Record 的入队成本。
func BenchmarkRecord(b *testing.B) {
	r, err := New(Config{SealBuckets: MaxSealBuckets}, filepath.Join(b.TempDir(), "a"), quiet())
	if err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	keys := make([]Key, 1024)
	for i := range keys {
		keys[i] = key(int64(i%64+1), fmt.Sprintf("h%d.example", i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			r.Record(keys[i%len(keys)], false)
			i++
		}
	})
	b.StopTimer()
	cancel()
	<-done
}
