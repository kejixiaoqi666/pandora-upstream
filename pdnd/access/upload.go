package access

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 上报用的读取：从本地留证文件里按游标取出还没确认交付的窗口。上传只读文件，不碰聚合协程与转发路径。

const cursorFile = "cursor.json"

// Cursor 标记一个面板目录里「已确认交付到哪里」：最后一个已确认窗口的结束时刻，以及它之后的文件位置。
// 游标只由 Ack 推进；丢了或回退只会让窗口重发，面板按窗口起止去重。
type Cursor struct {
	Through int64  `json:"through"` // 最后一个已确认窗口的结束时刻（unix 毫秒）
	Day     string `json:"day"`     // 所在日文件（UTC 日期）
	Off     int64  `json:"off"`     // 该日文件里最后一个已确认窗口之后的字节位置
}

// WindowData 是从文件里读出的一个窗口。
type WindowData struct {
	Start, End int64 // unix 毫秒
	Buckets    []Record
	Gaps       []Gap
}

// Pending 是一批待交付的窗口；Cursor 是交付这批之后的游标，确认后传给 Ack。
type Pending struct {
	Windows []WindowData
	Cursor  Cursor
}

// Pending 取 panel 目录里游标之后的窗口，累计桶数不超过 maxBuckets（至少取一个窗口；窗口不拆）。
// 正在写的文件尾部不完整时停在上一个完整窗口。没有新窗口返回空批。
func (r *Recorder) Pending(panel string, maxBuckets int) (Pending, error) {
	return r.store.pending(panel, maxBuckets)
}

// Ack 记下 c 之前的窗口已交付（面板已入库）。游标只前进。
func (r *Recorder) Ack(panel string, c Cursor) error {
	return r.store.ack(panel, c)
}

func (s *store) panelDir(panel string) string { return filepath.Join(s.root, panel) }

func (s *store) readCursor(panel string) Cursor {
	raw, err := os.ReadFile(filepath.Join(s.panelDir(panel), cursorFile))
	if err != nil {
		return Cursor{}
	}
	var c Cursor
	if json.Unmarshal(raw, &c) != nil {
		return Cursor{}
	}
	return c
}

func (s *store) ack(panel string, c Cursor) error {
	if c.Through == 0 && c.Day == "" {
		return nil
	}
	if old := s.readCursor(panel); c.Through < old.Through {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	dir := s.panelDir(panel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, cursorFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, cursorFile))
}

// dayFiles 列出面板目录里的日文件名（升序，不含摘要）。
func (s *store) dayFiles(panel string) []string {
	ents, err := os.ReadDir(s.panelDir(panel))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), fileSuffix) {
			out = append(out, strings.TrimSuffix(e.Name(), fileSuffix))
		}
	}
	return out // ReadDir 已按文件名排序，日期格式下字典序即时间序
}

func (s *store) pending(panel string, maxBuckets int) (Pending, error) {
	cur := s.readCursor(panel)
	out := Pending{Cursor: cur}
	buckets := 0
	for _, day := range s.dayFiles(panel) {
		if day < cur.Day {
			continue
		}
		off := int64(0)
		if day == cur.Day {
			off = cur.Off
		}
		wins, full, err := s.readMembers(panel, day, off, cur.Through, len(out.Windows), buckets, maxBuckets)
		for _, w := range wins {
			out.Windows = append(out.Windows, w.win)
			buckets += len(w.win.Buckets)
			out.Cursor = Cursor{Through: w.win.End, Day: day, Off: w.after}
		}
		if err != nil {
			return out, err
		}
		if !full {
			return out, nil // 凑够了，或尾部还没写完
		}
	}
	return out, nil
}

type readWindow struct {
	win   WindowData
	after int64 // 这个窗口之后的字节位置
}

// readMembers 从 off 起逐个读 gzip 成员。have/used 是前面文件已取的窗口数与桶数；再加这个窗口会超过 maxBuckets 且已取到至少一个窗口时，停在它之前（full=false）。
// 读到文件尾返回 full=true；文件尾部成员不完整（正在写）视为读到尾，不算错。
// 已封存（有摘要）的日文件里读不出来的成员是坏数据：跳过这个文件剩下的部分并计数，不让上传卡死。
func (s *store) readMembers(panel, day string, off, through int64, have, used, maxBuckets int) (wins []readWindow, full bool, err error) {
	path := filepath.Join(s.panelDir(panel), day+fileSuffix)
	f, err := os.Open(path)
	if err != nil {
		return nil, true, nil
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, true, nil
	}
	cr := &countReader{r: f}
	br := bufio.NewReader(cr)
	zr := new(gzip.Reader)
	pos := func() int64 { return off + cr.n - int64(br.Buffered()) }
	for {
		if err := zr.Reset(br); err != nil {
			return wins, true, s.badMember(path, err)
		}
		zr.Multistream(false)
		data, rerr := io.ReadAll(zr)
		if rerr != nil {
			return wins, true, s.badMember(path, rerr)
		}
		w, ok := parseWindow(data)
		if !ok {
			return wins, true, s.badMember(path, errors.New("窗口行无法解析"))
		}
		if w.End <= through {
			continue
		}
		used += len(w.Buckets)
		if have+len(wins) > 0 && used > maxBuckets {
			return wins, false, nil
		}
		wins = append(wins, readWindow{win: w, after: pos()})
	}
}

// badMember 处理读不出的成员：尾部（io.EOF、半个成员）正常结束；封存文件里的真损坏计数并告警。
func (s *store) badMember(path string, err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil
	}
	if _, serr := os.Stat(path + sumSuffix); serr != nil {
		return nil // 还在写的文件：下次再读
	}
	s.readErrors.Add(1)
	s.log.Warn("访问留证文件有读不出的成员，已跳过该文件剩余部分", "file", path, "err", err)
	return nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func parseWindow(data []byte) (WindowData, bool) {
	var w WindowData
	have := false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var rec Record
		if json.Unmarshal(line, &rec) != nil {
			return WindowData{}, false
		}
		switch rec.Kind {
		case "w":
			w.Start, w.End, have = rec.WS, rec.WE, true
		case "g":
			w.Gaps = append(w.Gaps, Gap{Reason: rec.Reason, Lost: rec.Lost})
		case "b":
			w.Buckets = append(w.Buckets, rec)
		}
	}
	return w, have
}
