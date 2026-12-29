package v6core

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
)

const (
	maxDefenseFrameRows uint64 = 16384
)

type defenseBucketRow struct {
	Source    string
	Scenario  uint8
	Detail    uint8
	Count     uint32
	FirstMS   int64
	LastMS    int64
	Level     uint8
	Auth      bool
	Obs       bool
	PortPairs uint32
	PortSame  uint32
	PortSeq   uint32
	Inbound   string
}

type defenseSnapshot struct {
	Epoch         uint64
	Seq           uint64
	StartMS       int64
	EndMS         int64
	Dropped       uint64
	RulesSeq      uint64
	RulesActive   uint32
	RulesRejected uint64
	RuleDrops     uint64
	WouldRuleDrop uint64
	GreyApplied   uint64
	WouldGrey     uint64
	SourceID      string
	Rows          []defenseBucketRow
}

type defenseReloadResult struct {
	OK       bool
	Seq      uint64
	Rules    uint32
	Deny     uint32
	Grey     uint32
	KeyID    string
	Reason   string
	SourceID string
}

type defenseFrameState struct {
	seq           uint64
	startMS       int64
	endMS         int64
	count         uint64
	dropped       uint64
	rulesSeq      uint64
	rulesActive   uint32
	rulesRejected uint64
	ruleDrops     uint64
	wouldRuleDrop uint64
	greyApplied   uint64
	wouldGrey     uint64
	sourceID      string
	rows          []defenseBucketRow
	valid         bool
}

func isDefenseStructuredLine(line string) bool {
	return strings.HasPrefix(line, "defense_snap_begin ") ||
		strings.HasPrefix(line, "defense_snap_end ") ||
		line == "defense_snap_abort" ||
		strings.HasPrefix(line, "defense_snap_abort ") ||
		strings.HasPrefix(line, "defense_bucket ") ||
		line == "defense_reload" ||
		strings.HasPrefix(line, "defense_reload ")
}

func (p *stderrParser) parseDefenseLine(line string) {
	if strings.HasPrefix(line, "defense_snap_begin ") {
		if p.defense != nil {
			p.discardDefense("nested defense begin")
		}
		f := &defenseFrameState{valid: true}
		fields, ok := parseFields(strings.TrimPrefix(line, "defense_snap_begin "))
		sourceID, srcOK := "", false
		if ok {
			sourceID, srcOK = parseSourceFieldsFlex(fields,
				"seq", "start_ms", "end_ms", "count", "dropped",
				"rules_seq", "rules_active", "rules_rejected",
				"rule_drops", "would_rule_drop", "grey_applied", "would_grey",
			)
		}
		if !ok || !srcOK ||
			!parseUintField(fields, "seq", &f.seq) || f.seq == 0 ||
			!parseInt64Field(fields, "start_ms", &f.startMS) ||
			!parseInt64Field(fields, "end_ms", &f.endMS) ||
			!parseUintField(fields, "count", &f.count) ||
			!parseUintField(fields, "dropped", &f.dropped) ||
			!parseUintField(fields, "rules_seq", &f.rulesSeq) ||
			!parseUint32Field(fields, "rules_active", &f.rulesActive) ||
			!parseUintField(fields, "rules_rejected", &f.rulesRejected) ||
			!parseUintField(fields, "rule_drops", &f.ruleDrops) ||
			!parseUintField(fields, "would_rule_drop", &f.wouldRuleDrop) ||
			!parseUintField(fields, "grey_applied", &f.greyApplied) ||
			!parseUintField(fields, "would_grey", &f.wouldGrey) {
			f.valid = false
		}
		f.sourceID = sourceID
		if f.count > maxDefenseFrameRows {
			p.discardDefense("defense frame row limit exceeded")
			return
		}
		f.rows = make([]defenseBucketRow, 0, minInt(int(f.count), maxPreallocRows))
		p.defense = f
		return
	}
	if line == "defense_snap_abort" || strings.HasPrefix(line, "defense_snap_abort ") {
		p.discardDefense("defense abort")
		return
	}
	if strings.HasPrefix(line, "defense_bucket ") {
		if p.defense == nil {
			return
		}
		if uint64(len(p.defense.rows)) >= p.defense.count {
			p.discardDefense("defense bucket count overflow")
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "defense_bucket "))
		row, rowOK := parseDefenseBucketFields(fields)
		if !ok || !rowOK {
			p.defense.valid = false
			return
		}
		p.defense.rows = append(p.defense.rows, row)
		return
	}
	if strings.HasPrefix(line, "defense_snap_end ") {
		if p.defense == nil {
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "defense_snap_end "))
		var seq uint64
		if !ok || !exactFields(fields, "seq") || !parseUintField(fields, "seq", &seq) ||
			seq != p.defense.seq || uint64(len(p.defense.rows)) != p.defense.count || !p.defense.valid {
			p.discardDefense("invalid defense frame")
			return
		}
		if p.defense.sourceID != "" {
			if last, seen := p.lastDefenseBySource[p.defense.sourceID]; seen && seq <= last {
				p.discardDefense("non-monotonic defense frame")
				return
			}
			p.lastDefenseBySource[p.defense.sourceID] = seq
		} else if !p.multiWorker {
			if seq <= p.lastDefense {
				p.discardDefense("non-monotonic defense frame")
				return
			}
			p.lastDefense = seq
		}
		snap := defenseSnapshot{
			Epoch:         p.activeEpoch,
			Seq:           seq,
			StartMS:       p.defense.startMS,
			EndMS:         p.defense.endMS,
			Dropped:       p.defense.dropped,
			RulesSeq:      p.defense.rulesSeq,
			RulesActive:   p.defense.rulesActive,
			RulesRejected: p.defense.rulesRejected,
			RuleDrops:     p.defense.ruleDrops,
			WouldRuleDrop: p.defense.wouldRuleDrop,
			GreyApplied:   p.defense.greyApplied,
			WouldGrey:     p.defense.wouldGrey,
			SourceID:      p.defense.sourceID,
			Rows:          append([]defenseBucketRow(nil), p.defense.rows...),
		}
		p.defense = nil
		if p.onDefense != nil {
			p.onDefense(snap)
		}
		return
	}
	if p.defense != nil {
		p.defense.valid = false
	}
}

func parseDefenseBucketFields(fields map[string]string) (defenseBucketRow, bool) {
	if !exactFields(fields, "src", "sc", "detail", "count", "first_ms", "last_ms", "level", "auth", "obs", "pp", "psame", "pseq", "inbound") {
		return defenseBucketRow{}, false
	}
	src := fields["src"]
	if _, err := netip.ParseAddr(src); err != nil {
		return defenseBucketRow{}, false
	}
	inbound := fields["inbound"]
	if inbound == "" {
		return defenseBucketRow{}, false
	}
	var sc, detail, level uint8
	var count, pp, psame, pseq uint32
	var firstMS, lastMS int64
	if !parseUint8Field(fields, "sc", &sc) ||
		!parseUint8Field(fields, "detail", &detail) ||
		!parseUint32Field(fields, "count", &count) ||
		!parseInt64Field(fields, "first_ms", &firstMS) ||
		!parseInt64Field(fields, "last_ms", &lastMS) ||
		!parseUint8Field(fields, "level", &level) ||
		!parseUint32Field(fields, "pp", &pp) ||
		!parseUint32Field(fields, "psame", &psame) ||
		!parseUint32Field(fields, "pseq", &pseq) {
		return defenseBucketRow{}, false
	}
	authRaw, obsRaw := fields["auth"], fields["obs"]
	if (authRaw != "0" && authRaw != "1") || (obsRaw != "0" && obsRaw != "1") {
		return defenseBucketRow{}, false
	}
	return defenseBucketRow{
		Source:    src,
		Scenario:  sc,
		Detail:    detail,
		Count:     count,
		FirstMS:   firstMS,
		LastMS:    lastMS,
		Level:     level,
		Auth:      authRaw == "1",
		Obs:       obsRaw == "1",
		PortPairs: pp,
		PortSame:  psame,
		PortSeq:   pseq,
		Inbound:   inbound,
	}, true
}

func (p *stderrParser) parseDefenseReloadLine(line string) {
	fields, ok := parseFields(strings.TrimPrefix(line, "defense_reload"))
	if !ok {
		p.discarded.Add(1)
		p.discardedDefense.Add(1)
		p.logger.Debug("v6 child stderr", "line", p.redactor.Redact(line))
		return
	}
	val, exists := fields["ok"]
	if !exists || (val != "0" && val != "1") {
		p.discarded.Add(1)
		p.discardedDefense.Add(1)
		p.logger.Debug("v6 child stderr", "line", p.redactor.Redact(line))
		return
	}
	sourceID, srcOK := parseReloadSourceID(fields)
	if !srcOK {
		p.discarded.Add(1)
		p.discardedDefense.Add(1)
		p.logger.Warn("discarding malformed v6 defense_reload line", "line", p.redactor.Redact(line))
		return
	}
	res := defenseReloadResult{
		OK:       val == "1",
		Reason:   p.redactor.Redact(fields["reason"]),
		KeyID:    fields["key_id"],
		SourceID: sourceID,
	}
	if _, hasSeq := fields["seq"]; hasSeq {
		if !parseUintField(fields, "seq", &res.Seq) {
			p.discarded.Add(1)
			p.discardedDefense.Add(1)
			return
		}
	}
	if _, hasRules := fields["rules"]; hasRules {
		if !parseUint32Field(fields, "rules", &res.Rules) {
			p.discarded.Add(1)
			p.discardedDefense.Add(1)
			return
		}
	}
	if _, hasDeny := fields["deny"]; hasDeny {
		if !parseUint32Field(fields, "deny", &res.Deny) {
			p.discarded.Add(1)
			p.discardedDefense.Add(1)
			return
		}
	}
	if _, hasGrey := fields["grey"]; hasGrey {
		if !parseUint32Field(fields, "grey", &res.Grey) {
			p.discarded.Add(1)
			p.discardedDefense.Add(1)
			return
		}
	}
	if p.onDefenseReload != nil {
		p.onDefenseReload(res)
	}
}

func (p *stderrParser) discardDefense(reason string) {
	p.discarded.Add(1)
	p.discardedDefense.Add(1)
	p.logger.Warn("discarding malformed v6 defense snapshot", "reason", reason)
	p.defense = nil
}

// parseReloadSourceID 解析 reload 行中可选的 worker / pid 来源标识；
// 同时出现时校验二者均为合法无符号整数，并优先返回 "w:<worker>"。
func parseReloadSourceID(fields map[string]string) (string, bool) {
	wRaw, hasW := fields["worker"]
	pRaw, hasP := fields["pid"]
	var wVal, pVal uint64
	if hasW {
		if !parseUintField(fields, "worker", &wVal) {
			return "", false
		}
	}
	if hasP {
		if !parseUintField(fields, "pid", &pVal) {
			return "", false
		}
	}
	if hasW {
		return "w:" + wRaw, true
	}
	if hasP {
		return "p:" + pRaw, true
	}
	return "", true
}

// parseSourceFieldsFlex 校验必选字段并允许额外携带可选的 worker 与/或 pid（均为无符号整数）。
func parseSourceFieldsFlex(fields map[string]string, required ...string) (string, bool) {
	reqSet := make(map[string]struct{}, len(required))
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return "", false
		}
		reqSet[name] = struct{}{}
	}
	for k := range fields {
		if _, ok := reqSet[k]; ok {
			continue
		}
		if k != "worker" && k != "pid" {
			return "", false
		}
	}
	return parseReloadSourceID(fields)
}

func parseInt64Field(fields map[string]string, key string, out *int64) bool {
	value, ok := fields[key]
	if !ok {
		return false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return false
	}
	*out = n
	return true
}

func parseUint32Field(fields map[string]string, key string, out *uint32) bool {
	var n uint64
	if !parseUintField(fields, key, &n) || n > math.MaxUint32 {
		return false
	}
	*out = uint32(n)
	return true
}

func parseUint8Field(fields map[string]string, key string, out *uint8) bool {
	var n uint64
	if !parseUintField(fields, key, &n) || n > math.MaxUint8 {
		return false
	}
	*out = uint8(n)
	return true
}

type defenseStatsCounters struct {
	ruleDrops     uint64
	wouldRuleDrop uint64
	greyApplied   uint64
	wouldGrey     uint64
	rulesRejected uint64
}

func (c *defenseStatsCounters) add(other defenseStatsCounters) {
	c.ruleDrops += other.ruleDrops
	c.wouldRuleDrop += other.wouldRuleDrop
	c.greyApplied += other.greyApplied
	c.wouldGrey += other.wouldGrey
	c.rulesRejected += other.rulesRejected
}

type defenseBucketKey struct {
	source   string
	scenario uint8
	detail   uint8
	inbound  string
}

// consumerScopePrefix 从 ScopedCore 拼接的 consumer 中识别 9 字节标签前缀（8 位小写十六进制 + '/'）。
func consumerScopePrefix(consumer string) string {
	if len(consumer) < core.TagScopeLen || consumer[core.TagScopeLen-1] != '/' {
		return ""
	}
	for i := 0; i < core.TagScopeLen-1; i++ {
		ch := consumer[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return ""
		}
	}
	return consumer[:core.TagScopeLen]
}

func scopeMatchesTag(prefix, tag string) bool {
	return prefix == "" || strings.HasPrefix(tag, prefix)
}

func validateDefenseMode(field, mode string) error {
	switch mode {
	case "off", "monitor", "enforce":
		return nil
	default:
		return fmt.Errorf("v6core defense: invalid %s mode %q", field, mode)
	}
}

func buildCandidateRules(cur map[uint64]defrules.Entry, curSeq uint64, b defrules.Bundle, now time.Time) (map[uint64]defrules.Entry, uint32, core.RulesResult, error) {
	if b.Seq <= curSeq {
		return nil, 0, core.RulesResult{}, defrules.ErrStale
	}
	next := make(map[uint64]defrules.Entry, len(cur)+len(b.Rules))
	var res core.RulesResult
	switch b.Kind {
	case defrules.Snapshot:
	case defrules.Delta:
		if b.BaseSeq != curSeq {
			return nil, 0, core.RulesResult{}, defrules.ErrNeedSnapshot
		}
		for id, entry := range cur {
			if now.Before(entry.Deadline) {
				next[id] = entry
			}
		}
	default:
		return nil, 0, core.RulesResult{}, fmt.Errorf("defrules: 未知的包种类 %d", b.Kind)
	}
	for _, r := range b.Rules {
		switch r.Op {
		case defrules.Deny, defrules.Grey:
			next[r.ID] = defrules.Entry{ID: r.ID, Level: r.Level, Prefix: r.Prefix, Reason: r.Reason, Deadline: now.Add(r.TTL)}
			res.Added++
		case defrules.Remove:
			if _, ok := next[r.ID]; ok {
				delete(next, r.ID)
				res.Removed++
			}
		default:
			return nil, 0, core.RulesResult{}, fmt.Errorf("defrules: 未知的操作 %d", r.Op)
		}
	}
	if len(next) > defrules.MaxTableRules {
		return nil, 0, core.RulesResult{}, defrules.ErrTableFull
	}
	deny := make([]defrules.Entry, 0, len(next))
	for _, entry := range next {
		if entry.Level != defrules.LevelDegrade && entry.Level != defrules.LevelTarpit {
			deny = append(deny, entry)
		}
	}
	denySet := defrules.Compile(deny)
	if err := (defrules.AuthBreaker{}).Check(denySet, now); err != nil {
		return nil, 0, core.RulesResult{}, err
	}
	res.Seq, res.Rules = b.Seq, len(next)
	return next, uint32(denySet.Len()), res, nil
}

// sanitizeFileErr 剥除 os.PathError / os.LinkError 中的绝对路径，避免日志泄露目录结构。
func sanitizeFileErr(err error) string {
	if err == nil {
		return ""
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Sprintf("%s: %s", pathErr.Op, sanitizeFileErr(pathErr.Err))
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return fmt.Sprintf("%s: %s", linkErr.Op, sanitizeFileErr(linkErr.Err))
	}
	return err.Error()
}

func isGreyDefenseLevel(level uint8) bool {
	return level == defrules.LevelDegrade || level == defrules.LevelTarpit
}

func effectiveDefenseMode(globalMode, levelMode string) string {
	if globalMode == "off" || levelMode == "off" {
		return "off"
	}
	if globalMode == "monitor" || levelMode == "monitor" {
		return "monitor"
	}
	if globalMode == "enforce" && levelMode == "enforce" {
		return "enforce"
	}
	return "off"
}

func activeDenyRulesCount(entries map[uint64]defrules.Entry, now time.Time) uint32 {
	if len(entries) == 0 {
		return 0
	}
	deny := make([]defrules.Entry, 0, len(entries))
	for _, entry := range entries {
		if now.Before(entry.Deadline) && !isGreyDefenseLevel(entry.Level) {
			deny = append(deny, entry)
		}
	}
	if len(deny) == 0 {
		return 0
	}
	return uint32(defrules.Compile(deny).Len())
}

// updateChainMinExpiry 维护当前 Snapshot+Delta 重放链的最早到期时间。
// 收到 Snapshot 时按该快照全部带 TTL 规则重新计算；收到 Delta 时仅用新增规则取 min，
// 绝不因过期或 Remove 而向后推迟（原 lastSnapshotEnv 中仍包含旧规则）。
func updateChainMinExpiry(cur time.Time, bundle defrules.Bundle, now time.Time) time.Time {
	if bundle.Kind == defrules.Snapshot {
		cur = time.Time{}
	}
	for _, r := range bundle.Rules {
		if r.Op != defrules.Deny && r.Op != defrules.Grey {
			continue
		}
		exp := now.Add(r.TTL)
		if cur.IsZero() || exp.Before(cur) {
			cur = exp
		}
	}
	return cur
}

func waitDefenseReloadACKs(ctx context.Context, p *childProcess, ch chan defenseReloadResult, expected int, wantSeq uint64, timeout time.Duration) (error, bool) {
	if expected < 1 {
		expected = 1
	}
	seenOK := make(map[string]struct{}, expected)
	anonOK := 0
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for len(seenOK)+anonOK < expected {
		select {
		case res := <-ch:
			if !res.OK {
				// 正向等待严禁将 stale_seq 计作成功，直接返回错误触发回滚重启。
				if res.Reason == "stale_seq" {
					return defrules.ErrStale, false
				}
				return fmt.Errorf("v6 defense reload rejected: %s", res.Reason), res.Reason == "breaker_tripped"
			}
			if wantSeq > 0 && res.Seq != wantSeq {
				return fmt.Errorf("v6 defense reload seq mismatch: got %d want %d", res.Seq, wantSeq), false
			}
			if res.SourceID != "" {
				seenOK[res.SourceID] = struct{}{}
			} else if expected == 1 {
				anonOK++
			}
			// 多核（expected > 1）严禁把空 SourceID 计入成功数。
		case <-p.done:
			return errors.New("v6 defense reload interrupted: child exited"), false
		case <-ctx.Done():
			return errors.New("v6 defense reload interrupted: engine stopped"), false
		case <-timer.C:
			return errors.New("v6 defense reload timed out"), false
		}
	}
	return nil, false
}

// drainTrailingUsersReload 在同一次 SIGHUP 完成 defense_reload 后短等排空连带触发的 users_reload 行，
// 防止残留到下一次 reloadUsers 造成跨轮误确认。返回是否在超时前收齐全部 expected 条唯一回执或子进程已退出。
func drainTrailingUsersReload(ctx context.Context, p *childProcess, ch chan reloadResult, expected int, timeout time.Duration) bool {
	if p == nil || ch == nil || !p.alive() {
		return true
	}
	if expected < 1 {
		expected = 1
	}
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	seen := make(map[string]struct{}, expected)
	anon := 0
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for len(seen)+anon < expected {
		select {
		case res := <-ch:
			if res.SourceID != "" {
				seen[res.SourceID] = struct{}{}
			} else if expected == 1 {
				anon++
			}
		case <-p.done:
			return true
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		}
	}
	return true
}

func foldDefenseStatsOffset(state *inboundState) {
	if state == nil {
		return
	}
	for _, counters := range state.defenseStatsBySource {
		state.defenseStatsOffset.add(counters)
	}
	state.defenseStatsBySource = nil
}

func drainDefenseReloadChan(ch chan defenseReloadResult) {
	if ch == nil {
		return
	}
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func mergeDefenseBucket(dst map[defenseBucketKey]*core.DefenseBucket, tag string, row defenseBucketRow) {
	key := defenseBucketKey{source: row.Source, scenario: row.Scenario, detail: row.Detail, inbound: tag}
	first, last := time.UnixMilli(row.FirstMS), time.UnixMilli(row.LastMS)
	existing := dst[key]
	if existing == nil {
		dst[key] = &core.DefenseBucket{
			Source: row.Source, Scenario: row.Scenario, Detail: row.Detail,
			Count: row.Count, First: first, Last: last, Inbound: tag,
			Level: row.Level, Authenticated: row.Auth, ObserveOnly: row.Obs,
			PortPairs: row.PortPairs, PortSame: row.PortSame, PortSeq: row.PortSeq,
		}
		return
	}
	existing.Count += row.Count
	if first.Before(existing.First) {
		existing.First = first
	}
	if last.After(existing.Last) {
		existing.Last = last
	}
	if row.Level > existing.Level {
		existing.Level = row.Level
	}
	existing.Authenticated = existing.Authenticated || row.Auth
	existing.ObserveOnly = existing.ObserveOnly || row.Obs
	existing.PortPairs += row.PortPairs
	existing.PortSame += row.PortSame
	existing.PortSeq += row.PortSeq
}
