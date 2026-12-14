package node

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/meter"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/google/uuid"
)

// 报告和待确认的绝对读数在同一个文件中发布。崩溃后先重发原 ID，
// 包括 ACK 已到、但只推进了一部分水位的情况。
type meterReport struct {
	ID   string
	Wall time.Time
	Rows []meter.Delta
}

func (s *Server) loadMeter() error {
	q := &s.drain
	path := filepath.Join(q.dir, "inflight.json")
	var r meterReport
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.Rows, err = meter.Pending(q.dir, maxTrafficEntriesPerReport, q.after)
		if err == nil && len(r.Rows) == 0 {
			q.after = meter.Mark{}
		}
		if err != nil || len(r.Rows) == 0 {
			return err
		}
		r.ID = uuid.NewString()
		r.Wall = s.clock().Round(0)
		data, err = json.Marshal(r)
		if err != nil {
			return err
		}
		if err = panel.WriteFileAtomic(path, data, 0600); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err = json.Unmarshal(data, &r); err != nil {
			return err
		}
		if uuid.Validate(r.ID) != nil || len(r.Rows) == 0 || len(r.Rows) > maxTrafficEntriesPerReport {
			return errors.New("计数报告损坏")
		}
	}
	var b trafficBuffer
	for _, row := range r.Rows {
		b.add(row.Node, []core.UserTraffic{{ID: row.ID, Upload: row.Up, Download: row.Down, ChainGroup: row.Group, ChainCode: row.Code}})
	}
	q.rows = r.Rows
	q.path = path
	q.in = &sealedReport{id: r.ID, entries: b.sortedEntries(), sealedWall: r.Wall, sealedMono: s.mono() - s.clock().Round(0).Sub(r.Wall)}
	return nil
}

func (q *drainQueue) confirmMeter() error {
	marks := make([]meter.Mark, len(q.rows))
	for i := range q.rows {
		marks[i] = q.rows[i].Mark
	}
	return meter.Confirm(q.dir, marks)
}
