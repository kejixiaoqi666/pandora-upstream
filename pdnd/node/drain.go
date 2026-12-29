package node

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/meter"
	"github.com/aegispanel/nodeagent/panel"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// drainQueue 与普通上报各自只有一份在途，不能把已封存的流量再并入 pending。
type drainQueue struct {
	after    meter.Mark
	stopping bool
	rows     []meter.Delta
	dir      string
	path     string
	in       *sealedReport
	// 同次移交的各份共用封存时间，不能每次换份就重置单调钟。
	batch      string
	sealedMono time.Duration
}

func prepareDrainDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("尾流量目录必须是绝对路径")
	}
	return os.MkdirAll(dir, 0700)
}

// SetDrainDir 在启动事件循环前设置该面板身份独占的尾流量目录。
func (s *Server) SetDrainDir(dir string) error {
	if err := prepareDrainDir(dir); err != nil {
		return err
	}
	s.drain = drainQueue{dir: dir}
	return nil
}

// PersistDrain 一次移交一个面板的一轮尾流量。返回错误时整轮未发布，可以原样重试；
// 成功后绝不能再交给 Shutdown 或再次调用（另一次调用代表新流量，会生成新 UUID）。
func PersistDrain(dir string, traffic map[string][]core.UserTraffic) error {
	if err := prepareDrainDir(dir); err != nil {
		return err
	}
	var b trafficBuffer
	for tag, rows := range traffic {
		// newNode 的本地 tag 就是节点 ID；下线的节点也要报。一次性快照不受长期缓冲上限截断。
		b.addLimited(tag, rows, math.MaxInt)
	}
	if b.empty() {
		return nil
	}
	stage, err := os.MkdirTemp(dir, ".writing-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	batch := fmt.Sprintf("drain-%019d-%s", time.Now().UnixNano(), uuid.NewString())
	i := 0
	for entries := range slices.Chunk(b.sortedEntries(), maxTrafficEntriesPerReport) {
		data, err := proto.Marshal(&nodev1.TrafficReport{ReportId: uuid.NewString(), Entries: entries})
		if err != nil {
			return err
		}
		name := fmt.Sprintf("%09d-%x.pb", i, sha256.Sum256(data))
		i++
		if err := panel.WriteFileAtomic(filepath.Join(stage, name), data, 0600); err != nil {
			return err
		}
	}
	// 唯一发布点。改名后子进程可能已经发出，目录同步失败也不能让调用方重新封一轮。
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := os.Rename(stage, filepath.Join(dir, batch)); err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		slog.Error("尾流量已发布但目录同步失败，禁止重新封存", "err", err)
	}
	return nil
}

// PersistReport 沿用已有 reportID 将单份已封存流量报告落盘到 dir/drain-...，
// 使用原始 sealedWall 作为批次时间戳，用于关停断链或超时时保留去重幂等性与过期语义。
func PersistReport(dir, reportID string, sealedWall time.Time, entries []*nodev1.TrafficEntry) error {
	if len(entries) == 0 {
		return nil
	}
	if err := uuid.Validate(reportID); err != nil {
		return fmt.Errorf("尾流量报告 ID 非法: %w", err)
	}
	if len(entries) > maxTrafficEntriesPerReport {
		return fmt.Errorf("尾流量报告条目数超过上限: %d", len(entries))
	}
	if err := prepareDrainDir(dir); err != nil {
		return err
	}
	data, err := proto.Marshal(&nodev1.TrafficReport{ReportId: reportID, Entries: entries})
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".writing-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	stamp := sealedWall.Round(0).UnixNano()
	if sealedWall.IsZero() {
		stamp = time.Now().UnixNano()
	}
	batch := fmt.Sprintf("drain-%019d-%s", stamp, uuid.NewString())
	name := fmt.Sprintf("%09d-%x.pb", 0, sha256.Sum256(data))
	if err := panel.WriteFileAtomic(filepath.Join(stage, name), data, 0600); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := os.Rename(stage, filepath.Join(dir, batch)); err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		slog.Error("尾流量报告已发布但目录同步失败，禁止重新封存", "report_id", reportID, "err", err)
	}
	return nil
}

// FlushDrain 只在事件循环中调用。每次空闲重新扫描，以便发现父进程稍后发布的批次。
func (s *Server) FlushDrain() {
	q := &s.drain
	if q.dir == "" || !s.connected || s.link == nil {
		return
	}
	for {
		if q.in == nil {
			s.loadDrain()
		}
		in := q.in
		if in == nil {
			return
		}
		now := s.clock().Round(0)
		if !now.Before(in.sealedWall) && !in.expired(now, s.mono(), maxInflightAge) {
			if !s.link.SendTraffic(&nodev1.TrafficReport{ReportId: in.id, Entries: in.entries}) {
				s.log.Debug("尾流量未发出，留待重发", "report_id", in.id)
			}
			return
		}
		if !s.removeDrain() {
			return
		}
		n := entriesBytes(in.entries)
		s.traffic.droppedReports++
		s.traffic.droppedBytes += n
		s.log.Error("尾流量超过去重时限或时钟回拨，已丢弃", "report_id", in.id, "字节", n)
	}
}

func (s *Server) loadDrain() {
	q := &s.drain
	dirs, err := os.ReadDir(q.dir)
	if err != nil {
		s.log.Error("读取尾流量目录失败", "err", err)
		return
	}
	for _, d := range dirs {
		name := d.Name()
		if !d.IsDir() || !strings.HasPrefix(name, "drain-") {
			continue
		}
		stamp, id, ok := strings.Cut(strings.TrimPrefix(name, "drain-"), "-")
		ns, err := strconv.ParseInt(stamp, 10, 64)
		if !ok || err != nil || uuid.Validate(id) != nil {
			continue
		}
		dir := filepath.Join(q.dir, name)
		files, err := os.ReadDir(dir)
		if err != nil {
			s.log.Error("读取尾流量批次失败", "err", err)
			continue
		}
		if len(files) == 0 {
			_ = os.Remove(dir)
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".pb") {
				continue
			}
			path := filepath.Join(dir, f.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				s.log.Error("读取尾流量失败", "err", err)
				continue
			}
			var r nodev1.TrafficReport
			if !strings.HasSuffix(f.Name(), fmt.Sprintf("-%x.pb", sha256.Sum256(data))) || proto.Unmarshal(data, &r) != nil || uuid.Validate(r.ReportId) != nil || len(r.Entries) == 0 || len(r.Entries) > maxTrafficEntriesPerReport {
				s.log.Error("尾流量报告损坏，跳过", "文件", path)
				continue
			}
			wall := time.Unix(0, ns)
			if q.batch != name {
				// 重启后只能从原封存墙钟恢复已过时长，之后两把尺子都量。
				q.batch = name
				q.sealedMono = s.mono() - s.clock().Round(0).Sub(wall)
			}
			q.path = path
			q.in = &sealedReport{id: r.ReportId, entries: r.Entries, sealedWall: wall, sealedMono: q.sealedMono}
			return
		}
	}
	if err := s.loadMeter(); err != nil {
		s.log.Error("封存流量失败，下轮重试", "err", err)
	}
}

func (s *Server) removeDrain() bool {
	q := &s.drain
	if err := q.confirmMeter(); err != nil {
		s.log.Error("保存流量水位失败", "err", err)
		return false
	}
	if err := os.Remove(q.path); err != nil && !os.IsNotExist(err) {
		s.log.Error("清理尾流量失败", "err", err)
		return false
	}
	if len(q.rows) == maxTrafficEntriesPerReport {
		q.after = q.rows[len(q.rows)-1].Mark
	} else if len(q.rows) > 0 {
		q.after = meter.Mark{}
	}
	q.rows = nil
	q.in = nil
	return true
}
