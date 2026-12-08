package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// 一项检查的状态：unknown（还没有结论，如从没收到过心跳）、ok、down。
const (
	stateUnknown = "unknown"
	stateOK      = "ok"
	stateDown    = "down"
)

// result 是一次探测的结论。State 为 ok、down（这一次失败）或 unknown（这一次给不出结论，不计失败）。
// Need 是连续失败几次才判 down，挡住一次性的网络抖动。
type result struct {
	Key, Kind, Name string
	State           string
	Message         string
	Need            int
	// QuietUntilOK：这一项从没通过时变 down 只记在状态页、不推送（从探测站这个位置本来就连不到的节点）
	QuietUntilOK bool
}

type checkState struct {
	Kind      string      `json:"kind"`
	Name      string      `json:"name"`
	State     string      `json:"state"`
	Fails     int         `json:"fails"`
	Since     time.Time   `json:"since"`
	Message   string      `json:"message"`
	CheckedAt time.Time   `json:"checked_at"`
	Failures  []time.Time `json:"failures_24h"`
	EverOK    bool        `json:"ever_ok"`
	Alerted   bool        `json:"alerted"` // 这一段 down 推送过
}

// change 是一次状态翻转：变 down 或从 down 恢复；只有它们会推送。
type change struct {
	Check    string    `json:"check"`
	Kind     string    `json:"kind"`
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Previous string    `json:"previous"`
	Since    time.Time `json:"since"`
	Message  string    `json:"message"`
}

type store struct {
	Checks map[string]*checkState `json:"checks"`
	Events []change               `json:"events"`
	Outbox []*outEvent            `json:"outbox"`
	path   string
}

const maxEvents = 300

func loadStore(dir string) *store {
	s := &store{Checks: map[string]*checkState{}, path: filepath.Join(dir, "state.json")}
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, s)
		if s.Checks == nil {
			s.Checks = map[string]*checkState{}
		}
	}
	return s
}

func (s *store) save() error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// apply 记下一批结论，返回其中翻转了的。
func (s *store) apply(now time.Time, rs []result) []change {
	var out []change
	for _, r := range rs {
		cs := s.Checks[r.Key]
		if cs == nil {
			cs = &checkState{State: stateUnknown, Since: now}
			s.Checks[r.Key] = cs
		}
		cs.Kind, cs.Name, cs.CheckedAt = r.Kind, r.Name, now
		cs.Failures = prune(cs.Failures, now)
		switch r.State {
		case stateUnknown:
			// 给不出结论（只有心跳会：接收端没有记录）：回到待定，不推送
			cs.Message, cs.Fails = r.Message, 0
			if cs.State != stateUnknown {
				cs.State, cs.Since, cs.Alerted = stateUnknown, now, false
			}
		case stateOK:
			cs.Fails, cs.Message, cs.EverOK = 0, r.Message, true
			if cs.State != stateOK {
				prev := cs.State
				cs.State, cs.Since = stateOK, now
				if prev == stateDown && cs.Alerted {
					out = append(out, change{r.Key, r.Kind, r.Name, stateOK, prev, now, r.Message})
				}
				cs.Alerted = false
			}
		default:
			cs.Fails++
			cs.Failures = append(cs.Failures, now)
			cs.Message = r.Message
			need := max(r.Need, 1)
			if cs.State != stateDown && cs.Fails >= need {
				prev := cs.State
				cs.State, cs.Since = stateDown, now
				if !r.QuietUntilOK || cs.EverOK {
					cs.Alerted = true
					out = append(out, change{r.Key, r.Kind, r.Name, stateDown, prev, now, r.Message})
				}
			}
		}
	}
	s.Events = append(s.Events, out...)
	if n := len(s.Events); n > maxEvents {
		s.Events = s.Events[n-maxEvents:]
	}
	return out
}

// retain 删掉这几类里不在 keep 中的检查（订阅里去掉、筛掉的节点，配置里删掉的页面与订阅）：不算恢复，不推送。
func (s *store) retain(keep map[string]bool, kinds ...string) {
	for k, cs := range s.Checks {
		if slices.Contains(kinds, cs.Kind) && !keep[k] {
			delete(s.Checks, k)
		}
	}
}

func (s *store) downCount() int {
	n := 0
	for _, cs := range s.Checks {
		if cs.State == stateDown {
			n++
		}
	}
	return n
}

// sorted 按「down 在前、同状态按类与名字」排好，给状态页用。
func (s *store) sorted() []struct {
	Key string
	*checkState
} {
	out := make([]struct {
		Key string
		*checkState
	}, 0, len(s.Checks))
	for k, cs := range s.Checks {
		out = append(out, struct {
			Key string
			*checkState
		}{k, cs})
	}
	rank := map[string]int{stateDown: 0, stateUnknown: 1, stateOK: 2}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return a.Key < b.Key
	})
	return out
}

func prune(ts []time.Time, now time.Time) []time.Time {
	cut := now.Add(-24 * time.Hour)
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	return ts[i:]
}
