package access

import (
	"context"
	"log/slog"
	"net/netip"
	"sort"
	"sync/atomic"
	"time"
)

// Key 是一个访问桶的键。UserID 小于等于 0 表示账号未知（回落、握手拨号、没有账号的协议），不记录。
type Key struct {
	UserID int64
	// Src 是来源 IP（完整地址，不并 /64：留证要的是真实来源）。
	Src netip.Addr
	// Inbound 是完整入站标签，多面板时带面板前缀（落盘时拆开）。
	Inbound string
	// Host 是目标域名（小写）；没有域名时是目标 IP 的文本；域名是按需嗅探补的时是「真实地址 sniffed:域名」（kernel sniffedAccessHost）。
	Host    string
	Port    uint16
	Network string
}

type event struct {
	key    Key
	at     int64 // unix 毫秒
	failed bool
}

type bucket struct {
	first, last int64 // unix 毫秒
	conns, fail uint32
}

// 缺口的原因。
const (
	GapQueueFull = "queue_full" // 转发路径到聚合协程的队列瞬时满，这一条没记上
	GapDiskError = "disk_error" // 写盘失败，暂存超过上限，最旧的窗口改记缺口
	GapDiskFull  = "disk_full"  // 留证目录到总量上限，暂存超过上限，最旧的窗口改记缺口
)

// Gap 是一段记录不完整的说明：Lost 是少记的连接次数。缺口和桶一起落盘、一起上报，面板据此提示「这段时间记录不完整」。
type Gap struct {
	Reason string
	Lost   uint64
}

// Record 是落盘的一行：桶（Kind "b"）或缺口（Kind "g"）。Panel 只用来分目录，不写进文件。
type Record struct {
	Panel  string `json:"-"`
	Kind   string `json:"k"`
	WS     int64  `json:"ws"`
	WE     int64  `json:"we"`
	First  int64  `json:"first,omitempty"`
	Last   int64  `json:"last,omitempty"`
	UID    int64  `json:"uid,omitempty"`
	Src    string `json:"src,omitempty"`
	In     string `json:"in,omitempty"`
	Dst    string `json:"dst,omitempty"`
	Port   uint16 `json:"port,omitempty"`
	Net    string `json:"net,omitempty"`
	Conns  uint32 `json:"conns,omitempty"`
	Fail   uint32 `json:"fail,omitempty"`
	Reason string `json:"reason,omitempty"`
	Lost   uint64 `json:"lost,omitempty"`
}

// Window 是封存的一个时间窗。窗口可以因内存阈值提前封存，起止时间就是实际的起止。
type Window struct {
	Start, End time.Time
	Records    []Record
	Gaps       []Gap
}

// Stats 是自进程启动起的累计计数，也是记录器的健康状态（上报面板用）。
type Stats struct {
	Queued         uint64 // 成功入队的连接次数
	LostQueueFull  uint64 // 队列满没记上的连接次数
	LostDisk       uint64 // 因写盘失败或目录满、暂存溢出而改记缺口的连接次数
	WindowsWritten uint64
	WriteErrors    uint64
	PendingBuckets int64 // 写盘失败暂存在内存里、还没落盘的桶数
	PrunedFiles    uint64
	ReadErrors     uint64 // 上报读文件时遇到的损坏成员数
}

// Recorder 是访问记录器。零值不可用，用 New 建；nil *Recorder 是关闭状态，Record 什么都不做。
type Recorder struct {
	cfg   Config
	store *store
	log   *slog.Logger
	clock func() time.Time

	ch  chan event
	ctl chan chan struct{}

	queued    atomic.Uint64
	lost      atomic.Uint64 // 自上次封存以来的队列满次数
	lostTotal atomic.Uint64
	lostDisk  atomic.Uint64
	pending   atomic.Int64

	// 以下只由 Run 所在的聚合协程读写。
	buckets  map[Key]*bucket
	winStart time.Time
	backlog  []Window
}

// New 建记录器；root 是留证根目录。目录建不起来返回错误。
func New(cfg Config, root string, log *slog.Logger) (*Recorder, error) {
	cfg, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	st, err := newStore(root, cfg, log)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	r := &Recorder{
		cfg: cfg, store: st, log: log, clock: time.Now,
		ch: make(chan event, cfg.QueueSize), ctl: make(chan chan struct{}),
		buckets: make(map[Key]*bucket),
	}
	r.winStart = r.clock()
	return r, nil
}

// Record 记一次访问（一条转发连接或一个 UDP 会话的建立）；failed 为真表示上游没拨通。
//
// 这是转发路径上唯一的入口：一次读时钟加一次非阻塞入队，不处理 map、不写盘、绝不等待。
// 队列瞬时满就放弃这一条并计数（落盘时写成缺口），不会拖慢连接。
func (r *Recorder) Record(k Key, failed bool) {
	if r == nil || k.UserID <= 0 {
		return
	}
	select {
	case r.ch <- event{key: k, at: r.clock().UnixMilli(), failed: failed}:
		r.queued.Add(1)
	default:
		r.lost.Add(1)
		r.lostTotal.Add(1)
	}
}

func (r *Recorder) add(ev event) {
	b := r.buckets[ev.key]
	if b == nil {
		b = &bucket{first: ev.at}
		r.buckets[ev.key] = b
	}
	b.last = ev.at
	if b.conns < ^uint32(0) {
		b.conns++
	}
	if ev.failed && b.fail < ^uint32(0) {
		b.fail++
	}
}

// ingest 把一个事件并进桶；桶数到阈值就提前封存（不丢不合并）。
func (r *Recorder) ingest(ev event) {
	r.add(ev)
	if len(r.buckets) >= r.cfg.SealBuckets {
		r.seal(r.clock())
	}
}

// drain 把队列里已有的事件全部并进桶（封存之前调，让边界前入队的事件进这个窗口）。
func (r *Recorder) drain() {
	for {
		select {
		case ev := <-r.ch:
			r.ingest(ev)
		default:
			return
		}
	}
}

// Run 是聚合协程：消费队列、按窗口边界封存并落盘，直到 ctx 结束；结束时把没封存的桶最后写一次。
// 写盘慢只会让队列积压（有上限，满了记缺口），不会反压到转发路径。
func (r *Recorder) Run(ctx context.Context) {
	window := r.cfg.window()
	timer := time.NewTimer(0)
	if !timer.Stop() {
		<-timer.C
	}
	arm := func() {
		now := r.clock()
		timer.Reset(now.Truncate(window).Add(window).Sub(now))
	}
	arm()
	defer timer.Stop()
	for {
		select {
		case ev := <-r.ch:
			r.ingest(ev)
		case done := <-r.ctl:
			r.drain()
			r.seal(r.clock())
			close(done)
		case <-timer.C:
			r.drain()
			r.seal(r.clock())
			arm()
		case <-ctx.Done():
			r.drain()
			r.seal(r.clock())
			st := r.Stats()
			r.log.Info("访问留证已停止", "queued", st.Queued, "lost_queue_full", st.LostQueueFull, "lost_disk", st.LostDisk,
				"windows_written", st.WindowsWritten, "write_errors", st.WriteErrors, "pending_buckets", st.PendingBuckets)
			return
		}
	}
}

// seal 把当前桶封成一个窗口交给落盘（失败的窗口留在 backlog 下次重试）。
func (r *Recorder) seal(end time.Time) {
	w := r.build(end)
	if len(w.Records) == 0 && len(w.Gaps) == 0 {
		r.deliver(nil)
		return
	}
	r.deliver(&w)
}

// build 取走当前桶（与队列满的计数）封成窗口，窗口从上一次封存的时刻起到 end。
func (r *Recorder) build(end time.Time) Window {
	w := Window{Start: r.winStart, End: end}
	if lost := r.lost.Swap(0); lost > 0 {
		w.Gaps = append(w.Gaps, Gap{Reason: GapQueueFull, Lost: lost})
	}
	r.winStart = end
	ws, we := w.Start.UnixMilli(), end.UnixMilli()
	for k, b := range r.buckets {
		panel, in := PanelOf(k.Inbound)
		w.Records = append(w.Records, Record{
			Panel: panel, Kind: "b", WS: ws, WE: we, First: b.first, Last: b.last,
			UID: k.UserID, Src: k.Src.String(), In: in, Dst: k.Host, Port: k.Port, Net: k.Network,
			Conns: b.conns, Fail: b.fail,
		})
	}
	r.buckets = make(map[Key]*bucket, len(r.buckets))
	sort.Slice(w.Records, func(i, j int) bool { return recordLess(w.Records[i], w.Records[j]) })
	return w
}

func recordLess(a, b Record) bool {
	switch {
	case a.Panel != b.Panel:
		return a.Panel < b.Panel
	case a.UID != b.UID:
		return a.UID < b.UID
	case a.Src != b.Src:
		return a.Src < b.Src
	case a.In != b.In:
		return a.In < b.In
	case a.Dst != b.Dst:
		return a.Dst < b.Dst
	case a.Port != b.Port:
		return a.Port < b.Port
	}
	return a.Net < b.Net
}

// deliver 先重试 backlog 里的旧窗口再写新窗口；写不进去的留在 backlog，超过暂存上限时最旧的窗口改记缺口（不静默）。
func (r *Recorder) deliver(w *Window) {
	if w != nil {
		r.backlog = append(r.backlog, *w)
	}
	for len(r.backlog) > 0 {
		err := r.store.write(r.backlog[0])
		if err != nil {
			r.log.Warn("访问留证写盘失败，暂存在内存里等待重试", "err", err, "backlog_windows", len(r.backlog))
			break
		}
		r.backlog = r.backlog[1:]
	}
	r.trimBacklog()
	r.store.housekeep(r.clock())
	r.pending.Store(int64(backlogBuckets(r.backlog)))
}

func backlogBuckets(ws []Window) int {
	n := 0
	for _, w := range ws {
		n += len(w.Records)
	}
	return n
}

// trimBacklog 在暂存的桶数超过上限时，把最旧的窗口的桶换成一条缺口（连接次数数得出来，缺口里写明少了多少、为什么）。
func (r *Recorder) trimBacklog() {
	reason := GapDiskError
	if r.store.diskFull.Load() {
		reason = GapDiskFull
	}
	for i := 0; i < len(r.backlog) && backlogBuckets(r.backlog) > r.cfg.MaxPendingBuckets; i++ {
		w := &r.backlog[i]
		if len(w.Records) == 0 {
			continue
		}
		var lost uint64
		for _, rec := range w.Records {
			lost += uint64(rec.Conns)
		}
		w.Gaps = append(w.Gaps, Gap{Reason: reason, Lost: lost})
		w.Records = nil
		r.lostDisk.Add(lost)
		r.log.Error("访问留证暂存溢出，最旧窗口的记录已丢失并记为缺口", "reason", reason, "lost", lost, "window_start", w.Start)
	}
}

// Stats 返回累计计数与健康状态。
func (r *Recorder) Stats() Stats {
	return Stats{
		Queued: r.queued.Load(), LostQueueFull: r.lostTotal.Load(), LostDisk: r.lostDisk.Load(),
		WindowsWritten: r.store.windows.Load(), WriteErrors: r.store.writeErrors.Load(),
		PendingBuckets: r.pending.Load(), PrunedFiles: r.store.pruned.Load(), ReadErrors: r.store.readErrors.Load(),
	}
}
