package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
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
	Gate         *gateIncident
}

// 暂停和判坏都是 down。一次故障内只推新增的服务器、规模扩大和判坏，不因名单缩短、换序或反复抖动重推。
type gateIncident struct {
	Bad     bool
	Stale   bool
	Servers []string
	Count   int
}

func (g *gateIncident) extend(next *gateIncident) bool {
	worse := next.Bad && !g.Bad || next.Stale && !g.Stale || next.Count > g.Count
	g.Bad = g.Bad || next.Bad
	g.Stale = g.Stale || next.Stale
	g.Count = max(g.Count, next.Count)
	for _, id := range next.Servers {
		if !slices.Contains(g.Servers, id) {
			g.Servers = append(g.Servers, id)
			worse = true
		}
	}
	return worse
}

type checkState struct {
	Kind      string        `json:"kind"`
	Name      string        `json:"name"`
	State     string        `json:"state"`
	Fails     int           `json:"fails"`
	Since     time.Time     `json:"since"`
	Message   string        `json:"message"`
	CheckedAt time.Time     `json:"checked_at"`
	Failures  []time.Time   `json:"failures_24h"`
	EverOK    bool          `json:"ever_ok"`
	Alerted   bool          `json:"alerted"` // 这一段 down 推送过
	Gate      *gateIncident `json:"gate_incident,omitempty"`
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
	// ErrSeen：心跳里报来过的报错标签与第一次见到的时间，24 小时内同一个标签只叫醒一次报错分组；
	// ErrPending 是见到了、还没推的（离上次叫醒 ErrWokeAt 不到 errWakeGap），下一次能推时一起推
	ErrSeen    map[string]time.Time `json:"err_seen,omitempty"`
	ErrPending []string             `json:"err_pending,omitempty"`
	ErrWokeAt  time.Time            `json:"err_woke_at,omitzero"`
	// RoundWoken：推过「收轮」的最近一个节点端版本，同一个版本只推一次
	RoundWoken string `json:"round_woken,omitempty"`
	// UpgradeWoken：推过的最近一个面板升级结果（单元名每次不同，所以每个单元推一次）；FreezeWoken：推过的冻结，
	// 带冻结号，同一版本解冻后再冻（号变了）、种类变了都会再推
	UpgradeWoken string `json:"upgrade_woken,omitempty"`
	FreezeWoken  string `json:"freeze_woken,omitempty"`
	// 发版兜底（release.go）：看过的最近一次 run、上一次 run 的 ready 结论、叫醒过的结论
	RelRun   int64                `json:"rel_run,omitempty"`
	RelReady string               `json:"rel_ready,omitempty"`
	RelWoken map[string]time.Time `json:"rel_woken,omitempty"`
	Samples  map[string]int64     `json:"samples,omitempty"`
	// nil 表示尚未建立基线；空表也要落盘，重启后不能把积压当历史。
	PanelTags       map[string]string `json:"panel_tags"`
	ReceiptFailures map[int64]bool    `json:"receipt_failures"`
	// RelSeen：最近一次读到「2 小时内的成功 run」的时间；超过 relStale 没读到就推 verify-error（兜底本身停了也是查不到）
	RelSeen time.Time `json:"rel_seen,omitzero"`
	path    string
}

// errWakeGap 是两次叫醒报错分组至少隔多久：12-10 生产 PG 内存耗尽时新标签 20 分钟里分三批冒出来，
// 每批开一次运行会几个运行同时去重、重复开修复线程；一次运行几分钟跑完，隔 30 分钟够
const errWakeGap = 30 * time.Minute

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
			cs.Gate = nil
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
			if r.Gate != nil {
				if cs.Gate == nil {
					cs.Gate = &gateIncident{}
				}
				if cs.Gate.extend(r.Gate) && cs.State == stateDown {
					out = append(out, change{r.Key, r.Kind, r.Name, stateDown, stateDown, now, r.Message})
				}
			}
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

// wakeErrors 记下心跳里的报错标签（逗号分隔；空的也要调，攒着的到时候要推），返回这一次该叫醒报错分组的标签：
// 24 小时内没见过的，连同之前攒着的；离上次叫醒不到 errWakeGap 时先攒着、返回空。
// 见过的标签 24 小时后再出现算新的（还在出：报错分组的去重会认出它已有修复线程）。
func (s *store) wakeErrors(now time.Time, labels string) []string {
	if s.ErrSeen == nil {
		s.ErrSeen = map[string]time.Time{}
	}
	for l, t := range s.ErrSeen {
		if now.Sub(t) >= 24*time.Hour {
			delete(s.ErrSeen, l)
		}
	}
	if labels != "" {
		for _, l := range strings.Split(labels, ",") {
			if _, ok := s.ErrSeen[l]; !ok {
				s.ErrSeen[l] = now
				s.ErrPending = append(s.ErrPending, l)
			}
		}
	}
	if len(s.ErrPending) == 0 || now.Sub(s.ErrWokeAt) < errWakeGap {
		return nil
	}
	out := s.ErrPending
	s.ErrPending, s.ErrWokeAt = nil, now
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
