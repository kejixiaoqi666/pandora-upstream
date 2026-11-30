package access

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const (
	fileSuffix = ".ndjson.gz"
	sumSuffix  = ".sum"
	dayLayout  = "2006-01-02"
	// DefaultPanel 是单面板部署（入站标签没有面板前缀）的目录名。
	DefaultPanel = "default"
)

// PanelOf 把完整入站标签拆成（面板目录名, 面板自己的标签）。多面板时标签带 core.TagScopePrefix 派生的
// 「8 位十六进制 + 斜杠」前缀，不同面板的留证必须分开存放；没有前缀就是单面板部署。
func PanelOf(tag string) (panel, inbound string) {
	if len(tag) > 9 && tag[8] == '/' && isHex(tag[:8]) {
		return tag[:8], tag[9:]
	}
	return DefaultPanel, tag
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// store 管留证目录：<root>/<面板>/<UTC 日期>.ndjson.gz，每个窗口追加一个 gzip 成员（整个文件仍是合法的 gzip）。
// 日期早于今天（UTC）的文件封存：旁边写 <文件名>.sum（sha256sum 格式）。只有超过保留期的天才会被删；
// 目录到总量上限时不删已有证据，新窗口写不进去（暂存、告警、必要时记缺口），由运维调大上限或清理。
type store struct {
	root string
	cfg  Config
	log  *slog.Logger

	windows     atomic.Uint64
	writeErrors atomic.Uint64
	pruned      atomic.Uint64
	readErrors  atomic.Uint64 // 上报读文件时遇到的损坏成员数
	// diskFull 为真表示最近一次写盘因目录到总量上限被拒（目录不够用时不删已有证据，新记录进暂存并告警）。
	diskFull atomic.Bool
}

func newStore(root string, cfg Config, log *slog.Logger) (*store, error) {
	if root == "" {
		return nil, fmt.Errorf("access: 留证目录为空")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("access: 建留证目录: %w", err)
	}
	if log == nil {
		log = slog.Default()
	}
	return &store{root: root, cfg: cfg, log: log}, nil
}

var errDiskFull = errors.New("access: 留证目录已到总量上限")

// write 把窗口按面板追加进当天的文件：每个面板一个 gzip 成员，只含该面板的桶；缺口说明（不含账号信息）写进每个有数据的面板，
// 窗口里没有桶时写进所有已有的面板目录（还没有目录就写 default）。没有桶也没有缺口不写文件。
func (s *store) write(w Window) error {
	if len(w.Records) == 0 && len(w.Gaps) == 0 {
		return nil
	}
	// 按结束时刻前一纳秒所在的 UTC 日归档：恰在零点结束的窗口属于前一天，跨零点的窗口算后一天。
	day := w.End.Add(-time.Nanosecond).UTC().Format(dayLayout)
	groups := map[string][]Record{}
	for _, r := range w.Records {
		groups[r.Panel] = append(groups[r.Panel], r)
	}
	if len(groups) == 0 {
		for _, p := range s.panels() {
			groups[p] = nil
		}
		if len(groups) == 0 {
			groups[DefaultPanel] = nil
		}
	}
	panels := make([]string, 0, len(groups))
	for p := range groups {
		panels = append(panels, p)
	}
	sort.Strings(panels)
	var firstErr error
	for _, p := range panels {
		if err := s.appendMember(p, day, groups[p], w); err != nil {
			s.writeErrors.Add(1)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.windows.Add(1)
	}
	return firstErr
}

// panels 列出已有的面板目录名。
func (s *store) panels() []string {
	ents, err := os.ReadDir(s.root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

type windowLine struct {
	Kind string `json:"k"`
	WS   int64  `json:"ws"`
	WE   int64  `json:"we"`
}

func (s *store) appendMember(panel, day string, recs []Record, w Window) error {
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	if err := enc.Encode(windowLine{Kind: "w", WS: w.Start.UnixMilli(), WE: w.End.UnixMilli()}); err != nil {
		return err
	}
	for _, g := range w.Gaps {
		if err := enc.Encode(Record{Kind: "g", WS: w.Start.UnixMilli(), WE: w.End.UnixMilli(), Reason: g.Reason, Lost: g.Lost}); err != nil {
			return err
		}
	}
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	var member bytes.Buffer
	zw := gzip.NewWriter(&member)
	if _, err := zw.Write(plain.Bytes()); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if used, err := s.usage(); err == nil && used+int64(member.Len()) > s.cfg.MaxBytes {
		s.diskFull.Store(true)
		return errDiskFull
	}
	s.diskFull.Store(false)
	dir := filepath.Join(s.root, panel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, day+fileSuffix), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(member.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

type fileEntry struct {
	path  string
	panel string
	day   time.Time
	size  int64
}

// list 列出所有日文件（不含 .sum），按日期升序、面板名升序。
func (s *store) list() ([]fileEntry, error) {
	panels, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	var out []fileEntry
	for _, p := range panels {
		if !p.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(s.root, p.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			name := f.Name()
			if !strings.HasSuffix(name, fileSuffix) {
				continue
			}
			day, err := time.Parse(dayLayout, strings.TrimSuffix(name, fileSuffix))
			if err != nil {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			out = append(out, fileEntry{path: filepath.Join(s.root, p.Name(), name), panel: p.Name(), day: day, size: info.Size()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].day.Equal(out[j].day) {
			return out[i].day.Before(out[j].day)
		}
		return out[i].panel < out[j].panel
	})
	return out, nil
}

// usage 是留证目录里日文件与摘要的总字节数。
func (s *store) usage() (int64, error) {
	var total int64
	err := filepath.WalkDir(s.root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// housekeep 封存早于今天的日文件、删超过保留期的。总量超限不在这里删（见 write）：留证目录满了，旧证据比新证据先保住，
// 由 write 拒绝并告警。今天的文件任何时候都不删。
func (s *store) housekeep(now time.Time) {
	files, err := s.list()
	if err != nil {
		s.log.Warn("访问留证列目录失败", "err", err)
		return
	}
	today := now.UTC().Truncate(24 * time.Hour)
	cutoff := today.AddDate(0, 0, -s.cfg.RetentionDays)
	for _, f := range files {
		if !f.day.Before(today) {
			continue
		}
		if f.day.Before(cutoff) {
			s.remove(f)
			continue
		}
		if err := s.seal(f); err != nil {
			s.log.Warn("访问留证封存摘要失败", "file", f.path, "err", err)
		}
	}
}

func (s *store) remove(f fileEntry) {
	if err := os.Remove(f.path); err != nil {
		s.log.Warn("访问留证删旧文件失败", "file", f.path, "err", err)
		return
	}
	_ = os.Remove(f.path + sumSuffix)
	s.pruned.Add(1)
}

// seal 给早于今天的日文件写 SHA-256 摘要（已有就不重写；文件封存后不再追加）。
func (s *store) seal(f fileEntry) error {
	sumPath := f.path + sumSuffix
	if _, err := os.Stat(sumPath); err == nil {
		return nil
	}
	h, err := fileSHA256(f.path)
	if err != nil {
		return err
	}
	tmp := sumPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(h+"  "+filepath.Base(f.path)+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, sumPath)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
