package v6core

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func drainReloadChan(ch chan reloadResult) {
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

// waitSourceACKs 按唯一来源收齐 expected 条通知；多核（expected > 1）严禁使用空 SourceID 凑数。
// 返回实际收齐的唯一来源数。
func waitSourceACKs(ctx context.Context, ch chan sourceNotify, expected int, timeout time.Duration) int {
	if expected < 1 {
		expected = 1
	}
	seen := make(map[string]struct{}, expected)
	anon := 0
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for len(seen)+anon < expected {
		select {
		case ev := <-ch:
			if ev.sourceID != "" {
				seen[ev.sourceID] = struct{}{}
			} else if expected == 1 {
				anon++
			}
			// 多核（expected > 1）忽略空 sourceID，禁止匿名帧凑数。
		case <-ctx.Done():
			return len(seen) + anon
		case <-timer.C:
			return len(seen) + anon
		}
	}
	return len(seen) + anon
}

func (e *Engine) commitTraffic(tag string, epoch uint64, snapshot trafficSnapshot) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || state.epoch != epoch || snapshot.Epoch != epoch {
		return
	}
	if snapshot.SourceID != "" || state.workerDecision.Effective <= 1 {
		lastSeen, ended := ensureTrafficMaps(state, snapshot.SourceID)
		for _, row := range snapshot.Rows {
			if row.UID == 0 || row.UID > probeWireUID {
				e.logger.Warn("v6 traffic invalid uid dropped", "tag", tag, "uid", row.UID)
				continue
			}
			if prevEnded, ok := ended[row.UID]; ok && prevEnded == row.Gen {
				continue
			}
			previous, exists := lastSeen[row.UID]
			var up, down uint64
			switch {
			case !exists:
				up, down = row.Up, row.Down
			case row.Gen < previous.gen:
				continue
			case row.Gen > previous.gen:
				up, down = row.Up, row.Down
			case row.Up < previous.up || row.Down < previous.down:
				e.logger.Warn("v6 traffic counter regressed", "tag", tag, "uid", unmapWireUIDToPanel(row.UID))
				continue
			default:
				up, down = row.Up-previous.up, row.Down-previous.down
			}
			lastSeen[row.UID] = seenTraffic{gen: row.Gen, up: row.Up, down: row.Down}
			addPendingTraffic(state, row.UID, up, down)
			if row.Final {
				ended[row.UID] = row.Gen
			}
		}
	} else {
		for _, row := range snapshot.Rows {
			if row.UID == 0 || row.UID > probeWireUID {
				e.logger.Warn("v6 traffic invalid uid dropped", "tag", tag, "uid", row.UID)
				continue
			}
			e.commitAnonMultiWorkerRow(state, snapshot.Seq, row)
		}
	}
	state.trafficSeq = snapshot.Seq
	state.trafficRecvSeq++
	notifyUint(state.trafficNotify, state.trafficRecvSeq)
	notifySource(state.trafficSourceNotify, state.trafficRecvSeq, snapshot.SourceID)
}

func ensureTrafficMaps(state *inboundState, sourceID string) (map[uint64]seenTraffic, map[uint64]uint64) {
	if sourceID == "" && state.lastSeenBySource == nil {
		if state.lastSeen == nil {
			state.lastSeen = make(map[uint64]seenTraffic)
		}
		if state.ended == nil {
			state.ended = make(map[uint64]uint64)
		}
		return state.lastSeen, state.ended
	}
	if state.lastSeenBySource == nil {
		state.lastSeenBySource = make(map[string]map[uint64]seenTraffic)
	}
	if state.endedBySource == nil {
		state.endedBySource = make(map[string]map[uint64]uint64)
	}
	lastSeen := state.lastSeenBySource[sourceID]
	if lastSeen == nil {
		lastSeen = make(map[uint64]seenTraffic)
		state.lastSeenBySource[sourceID] = lastSeen
	}
	ended := state.endedBySource[sourceID]
	if ended == nil {
		ended = make(map[uint64]uint64)
		state.endedBySource[sourceID] = ended
	}
	return lastSeen, ended
}

func addPendingTraffic(state *inboundState, uid, up, down uint64) {
	if up == 0 && down == 0 {
		return
	}
	if uid == 0 || uid > probeWireUID {
		return
	}
	if state.pending == nil {
		state.pending = make(map[uint64]core.UserTraffic)
	}
	panelID := unmapWireUIDToPanel(uid)
	traffic := state.pending[uid]
	traffic.ID = panelID
	if user, ok := state.byID[panelID]; ok {
		traffic.ChainCode, traffic.ChainGroup = user.ChainCode, user.ChainGroup
	}
	traffic.Upload = saturatingAdd(traffic.Upload, up)
	traffic.Download = saturatingAdd(traffic.Download, down)
	state.pending[uid] = traffic
}

func saturatingAddU64(a, b uint64) uint64 {
	if a > ^uint64(0)-b {
		return ^uint64(0)
	}
	return a + b
}

func (e *Engine) commitAnonMultiWorkerRow(state *inboundState, seq uint64, row trafficSnapshotRow) {
	if state.anonSlots == nil {
		state.anonSlots = make(map[uint64][]anonTrafficSlot)
	}
	maxSlots := state.workerDecision.Effective
	if maxSlots < 1 {
		maxSlots = 1
	}
	slots := state.anonSlots[row.UID]
	bestIdx := -1
	bestDelta := ^uint64(0)
	bestSeqGap := ^uint64(0)
	for i, slot := range slots {
		if slot.lastSeq >= seq {
			continue
		}
		var matches bool
		var delta uint64
		switch {
		case row.Gen == slot.gen:
			if slot.hasEnded && slot.endedGen == row.Gen {
				continue
			}
			if row.Up >= slot.up && row.Down >= slot.down {
				matches = true
				delta = saturatingAddU64(row.Up-slot.up, row.Down-slot.down)
			}
		case row.Gen > slot.gen:
			matches = true
			delta = saturatingAddU64(row.Up, row.Down)
		}
		if !matches {
			continue
		}
		seqGap := seq - slot.lastSeq
		if bestIdx == -1 || delta < bestDelta || (delta == bestDelta && seqGap < bestSeqGap) {
			bestIdx = i
			bestDelta = delta
			bestSeqGap = seqGap
		}
	}
	var up, down uint64
	if bestIdx >= 0 {
		slot := slots[bestIdx]
		if row.Gen > slot.gen {
			up, down = row.Up, row.Down
		} else {
			up, down = row.Up-slot.up, row.Down-slot.down
		}
		slot.lastSeq = seq
		slot.gen = row.Gen
		slot.up = row.Up
		slot.down = row.Down
		if row.Final {
			slot.endedGen = row.Gen
			slot.hasEnded = true
		}
		slots[bestIdx] = slot
		state.anonSlots[row.UID] = slots
	} else if len(slots) < maxSlots {
		slot := anonTrafficSlot{lastSeq: seq, gen: row.Gen, up: row.Up, down: row.Down}
		if row.Final {
			slot.endedGen = row.Gen
			slot.hasEnded = true
		}
		state.anonSlots[row.UID] = append(slots, slot)
		up, down = row.Up, row.Down
	} else {
		e.logger.Warn("v6 multi-worker traffic counter regressed", "tag", state.tag, "uid", unmapWireUIDToPanel(row.UID))
		return
	}
	addPendingTraffic(state, row.UID, up, down)
}

func saturatingAdd(current int64, delta uint64) int64 {
	const maxInt64 = uint64(^uint64(0) >> 1)
	if delta > maxInt64 || current > int64(maxInt64-delta) {
		return int64(maxInt64)
	}
	return current + int64(delta)
}

func mergePendingMap(dst, src map[uint64]core.UserTraffic) {
	for id, item := range src {
		current := dst[id]
		if current.ID == 0 {
			current.ID = item.ID
			current.ChainCode, current.ChainGroup = item.ChainCode, item.ChainGroup
		}
		current.Upload = saturatingAdd(current.Upload, uint64(maxInt64(item.Upload)))
		current.Download = saturatingAdd(current.Download, uint64(maxInt64(item.Download)))
		dst[id] = current
	}
}

func maxInt64(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}

func takePendingMap(pending map[uint64]core.UserTraffic) []core.UserTraffic {
	result := make([]core.UserTraffic, 0, len(pending))
	for _, item := range pending {
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID != result[j].ID {
			return result[i].ID < result[j].ID
		}
		return result[i].ChainCode < result[j].ChainCode
	})
	return result
}

func (e *Engine) ensureCarryLocked(tag string) map[uint64]core.UserTraffic {
	if e.carryPending == nil {
		e.carryPending = make(map[string]map[uint64]core.UserTraffic)
	}
	if e.carryPending[tag] == nil {
		e.carryPending[tag] = make(map[uint64]core.UserTraffic)
	}
	return e.carryPending[tag]
}
func mergeOnlineSnapshot(dst map[int64]map[string]struct{}, rows []onlineSnapshotRow) {
	for _, row := range rows {
		if row.UID == 0 || row.UID <= -2 || row.Device == "" {
			continue
		}
		panelUID := row.UID
		if panelUID > 0 {
			panelUID = unmapWireUIDToPanel(uint64(panelUID))
		}
		if dst[panelUID] == nil {
			dst[panelUID] = make(map[string]struct{})
		}
		dst[panelUID][row.Device] = struct{}{}
	}
}

func flattenOnlineMap(online map[int64]map[string]struct{}) map[int64][]string {
	result := make(map[int64][]string, len(online))
	for uid, devices := range online {
		for device := range devices {
			result[uid] = append(result[uid], device)
		}
		sort.Strings(result[uid])
	}
	return result
}

func unionOnlineBySource(bySource map[string]map[int64]map[string]struct{}) map[int64]map[string]struct{} {
	union := make(map[int64]map[string]struct{})
	for _, srcMap := range bySource {
		for uid, devs := range srcMap {
			if union[uid] == nil {
				union[uid] = make(map[string]struct{})
			}
			for dev := range devs {
				union[uid][dev] = struct{}{}
			}
		}
	}
	return union
}

func (e *Engine) commitOnline(tag string, epoch uint64, snapshot onlineSnapshot) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || state.epoch != epoch || snapshot.Epoch != epoch {
		return
	}
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	if expected > 1 {
		if snapshot.SourceID == "" {
			// 多核下严禁接受空 SourceID，杜绝匿名帧污染或重复发布。
			e.logger.Warn("discarding anonymous v6 online snapshot in multi-worker mode", "tag", tag, "seq", snapshot.Seq)
			return
		}
		perSource := make(map[int64]map[string]struct{})
		mergeOnlineSnapshot(perSource, snapshot.Rows)
		if state.onlineRoundActive {
			if state.onlineRoundBySource == nil {
				state.onlineRoundBySource = make(map[string]map[int64]map[string]struct{})
			}
			state.onlineRoundBySource[snapshot.SourceID] = perSource
		} else {
			if state.onlineBySource == nil {
				state.onlineBySource = make(map[string]map[int64]map[string]struct{})
			}
			state.onlineBySource[snapshot.SourceID] = perSource
			state.online = flattenOnlineMap(unionOnlineBySource(state.onlineBySource))
		}
		state.onlineSeq = snapshot.Seq
		state.onlineRecvSeq++
		notifyUint(state.onlineNotify, state.onlineRecvSeq)
		notifySource(state.onlineSourceNotify, state.onlineRecvSeq, snapshot.SourceID)
		return
	}
	online := make(map[int64]map[string]struct{})
	mergeOnlineSnapshot(online, snapshot.Rows)
	state.online = flattenOnlineMap(online)
	state.onlineSeq = snapshot.Seq
	state.onlineRecvSeq++
	notifyUint(state.onlineNotify, state.onlineRecvSeq)
	notifySource(state.onlineSourceNotify, state.onlineRecvSeq, snapshot.SourceID)
}

func (e *Engine) commitReload(tag string, epoch uint64, result reloadResult) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || state.epoch != epoch {
		return
	}
	select {
	case state.reloadNotify <- result:
	default:
	}
}

func (e *Engine) GetTraffic(tag string) ([]core.UserTraffic, error) {
	e.mu.Lock()
	state := e.inbounds[tag]
	if state == nil {
		if pending := e.carryPending[tag]; len(pending) > 0 {
			traffic := takePendingMap(pending)
			delete(e.carryPending, tag)
			e.mu.Unlock()
			return traffic, nil
		}
		e.mu.Unlock()
		return nil, fmt.Errorf("v6core: inbound %q not found", tag)
	}
	e.mu.Unlock()

	state.trafficPollMu.Lock()
	defer state.trafficPollMu.Unlock()

	e.mu.Lock()
	if e.inbounds[tag] != state || state.stopping || e.stopping {
		if pending := e.carryPending[tag]; len(pending) > 0 {
			mergePendingMap(state.pending, pending)
			delete(e.carryPending, tag)
		}
		traffic := takePending(state)
		e.mu.Unlock()
		return traffic, nil
	}
	p := state.process
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	want := state.workerDecision.Effective
	if want < 1 {
		want = 1
	}
	if state.trafficSourceNotify == nil {
		state.trafficSourceNotify = make(chan sourceNotify, notifyChanCap(want))
	}
	if p != nil {
		drainSourceChan(state.trafficSourceNotify)
	}
	notifyCh := state.trafficSourceNotify
	e.mu.Unlock()
	if p != nil {
		if err := p.signal(sigWINCH); err == nil {
			if got := waitSourceACKs(ctx, notifyCh, want, 2*time.Second); got < want {
				e.warnLog("v6 traffic snapshot poll incomplete", "tag", tag, "got", got, "want", want, "missing", want-got)
			}
		}
	}
	e.mu.Lock()
	if pending := e.carryPending[tag]; len(pending) > 0 {
		mergePendingMap(state.pending, pending)
		delete(e.carryPending, tag)
	}
	traffic := takePending(state)
	e.mu.Unlock()
	return traffic, nil
}

func (e *Engine) Close() error {
	_, err := e.CloseAndDrainTraffic()
	return err
}

func (e *Engine) CloseAndDrainTraffic() (map[string][]core.UserTraffic, error) {
	e.mu.Lock()
	if !e.started || e.stopping {
		e.mu.Unlock()
		return map[string][]core.UserTraffic{}, nil
	}
	e.stopping = true
	cancel, certStop, certDone := e.cancel, e.certStop, e.certDone
	e.certStop = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if certStop != nil {
		close(certStop)
	}

	e.applyMu.Lock()
	e.mu.Lock()
	states := make([]*inboundState, 0, len(e.inbounds))
	for _, state := range e.inbounds {
		states = append(states, state)
	}
	e.mu.Unlock()
	result := make(map[string][]core.UserTraffic)
	var firstErr error
	for _, state := range states {
		state.reloadMu.Lock()
		e.mu.Lock()
		state.stopping = true
		e.mu.Unlock()
		if err := e.stopInbound(state); err != nil && firstErr == nil {
			e.mu.Lock()
			users := usersFromMap(state.users)
			e.mu.Unlock()
			redactor := e.redactorForInbound(state.spec, state.resolved, users)
			firstErr = redactWrapped(redactor, err)
		}
		e.mu.Lock()
		if pending := e.carryPending[state.tag]; len(pending) > 0 {
			mergePendingMap(state.pending, pending)
			delete(e.carryPending, state.tag)
		}
		result[state.tag] = takePending(state)
		if e.inbounds[state.tag] == state {
			delete(e.inbounds, state.tag)
		}
		e.mu.Unlock()
		_ = os.RemoveAll(state.dir)
		state.reloadMu.Unlock()
	}
	e.mu.Lock()
	for tag, pending := range e.carryPending {
		if _, exists := result[tag]; !exists {
			result[tag] = takePendingMap(pending)
		}
	}
	e.carryPending = make(map[string]map[uint64]core.UserTraffic)
	e.inbounds = make(map[string]*inboundState)
	e.started = false
	e.mu.Unlock()
	e.applyMu.Unlock()
	if certDone != nil {
		<-certDone
	}
	return result, firstErr
}

func (e *Engine) resolveRealityFallback(ctx context.Context, dest string) (string, error) {
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(dest)
	if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(port) == "" {
		return "", fmt.Errorf("v6core: invalid reality fallback destination")
	}
	if ip := net.ParseIP(host); ip != nil {
		ip4 := ip.To4()
		if ip4 == nil {
			return "", fmt.Errorf("v6core: reality fallback requires IPv4 address")
		}
		return net.JoinHostPort(ip4.String(), port), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lookup := e.opts.LookupIPv4
	if lookup == nil {
		lookup = func(c context.Context, h string) ([]net.IP, error) {
			return net.DefaultResolver.LookupIP(c, "ip4", h)
		}
	}
	ips, err := lookup(lookupCtx, host)
	if err != nil {
		return "", fmt.Errorf("v6core: resolve reality fallback %q failed: %w", host, err)
	}
	for _, ip := range ips {
		if ip4 := ip.To4(); ip4 != nil {
			return net.JoinHostPort(ip4.String(), port), nil
		}
	}
	return "", fmt.Errorf("v6core: reality fallback %q resolved to no IPv4 address", host)
}

func replaceArgValue(args []string, flag, value string) []string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			args[i+1] = value
			return args
		}
	}
	return append(args, flag, value)
}

var _ core.Core = (*Engine)(nil)
var _ io.Closer = (*Engine)(nil)
