package v6core

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
)

const (
	stderrStructQueueSize        = 32768
	stderrLogQueueSize           = 4096
	maxStderrLineBytes           = 1024 * 1024
	maxTrafficFrameRows   uint64 = 8192
	maxOnlineFrameRows    uint64 = 16384
	maxPreallocRows              = 4096
)

type trafficSnapshotRow struct {
	UID, Gen, Up, Down uint64
	Final              bool
}

type trafficSnapshot struct {
	Epoch, Seq, Dropped uint64
	SourceID            string
	Rows                []trafficSnapshotRow
}

type onlineSnapshotRow struct {
	UID    int64
	Device string
	Conns  int
	Source string
}

type onlineSnapshot struct {
	Epoch, Seq uint64
	SourceID   string
	Rows       []onlineSnapshotRow
}

type reloadResult struct {
	OK       bool
	Reason   string
	SourceID string
}

// stderrParser 不持有任何 Engine 互斥锁。读协程仅负责把行分流到结构化/日志两条独立队列，
// 解析协程按 FIFO 顺序校验完整帧后触发回调。
type stderrParser struct {
	routingAck          chan bool
	structCh            chan string
	logCh               chan string
	activeEpoch         uint64
	redactor            Redactor
	logger              *slog.Logger
	onTraffic           func(trafficSnapshot)
	onOnline            func(onlineSnapshot)
	onReload            func(reloadResult)
	onDefense           func(defenseSnapshot)
	onDefenseReload     func(defenseReloadResult)
	traffic             *trafficFrameState
	online              *onlineFrameState
	defense             *defenseFrameState
	multiWorker         bool
	lastTraffic         uint64
	lastOnline          uint64
	lastDefense         uint64
	lastTrafficBySource map[string]uint64
	lastOnlineBySource  map[string]uint64
	lastDefenseBySource map[string]uint64
	discarded           atomic.Uint64
	discardedTraffic    atomic.Uint64
	discardedOnline     atomic.Uint64
	discardedDefense    atomic.Uint64
	readDone            chan struct{}
	done                chan struct{}
}

type trafficFrameState struct {
	seq, count, dropped uint64
	sourceID            string
	rows                []trafficSnapshotRow
	valid               bool
}

type onlineFrameState struct {
	seq, users, devices uint64
	sourceID            string
	rows                []onlineSnapshotRow
	valid               bool
}

func newStderrParser(epoch uint64, redactor Redactor, logger *slog.Logger, onTraffic func(trafficSnapshot), onOnline func(onlineSnapshot), onReload func(reloadResult)) *stderrParser {
	return newStderrParserWithWorkers(epoch, redactor, logger, onTraffic, onOnline, onReload, false)
}

func newStderrParserWithWorkers(epoch uint64, redactor Redactor, logger *slog.Logger, onTraffic func(trafficSnapshot), onOnline func(onlineSnapshot), onReload func(reloadResult), multiWorker bool) *stderrParser {
	if logger == nil {
		logger = slog.Default()
	}
	if redactor == nil {
		redactor = noopRedactor{}
	}
	p := &stderrParser{
		structCh:            make(chan string, stderrStructQueueSize),
		logCh:               make(chan string, stderrLogQueueSize),
		activeEpoch:         epoch,
		redactor:            redactor,
		logger:              logger,
		onTraffic:           onTraffic,
		onOnline:            onOnline,
		onReload:            onReload,
		multiWorker:         multiWorker,
		lastTrafficBySource: make(map[string]uint64),
		lastOnlineBySource:  make(map[string]uint64),
		lastDefenseBySource: make(map[string]uint64),
		readDone:            make(chan struct{}),
		done:                make(chan struct{}),
	}
	return p
}

// start 绑定 OS stderr 管道；读循环绝不阻塞在解析回调上。
// 单行超过 maxStderrLineBytes 时丢弃至下一个换行符，不关闭管道。
func (p *stderrParser) start(reader io.ReadCloser) {
	go func() {
		defer reader.Close()
		defer close(p.readDone)
		defer close(p.structCh)
		defer close(p.logCh)
		br := bufio.NewReaderSize(reader, 64*1024)
		var lineBuf []byte
		overflow := false
		for {
			frag, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !overflow {
					if len(lineBuf)+len(frag) > maxStderrLineBytes {
						overflow = true
						lineBuf = lineBuf[:0]
					} else {
						lineBuf = append(lineBuf, frag...)
					}
				}
				continue
			}
			if len(frag) > 0 || len(lineBuf) > 0 {
				if overflow {
					p.discarded.Add(1)
					p.logger.Warn("discarding oversized v6 stderr line", "max_bytes", maxStderrLineBytes)
					overflow = false
					lineBuf = lineBuf[:0]
				} else if len(lineBuf)+len(frag) > maxStderrLineBytes {
					p.discarded.Add(1)
					p.logger.Warn("discarding oversized v6 stderr line", "max_bytes", maxStderrLineBytes)
					lineBuf = lineBuf[:0]
				} else {
					var raw string
					if len(lineBuf) == 0 {
						raw = string(frag)
					} else {
						lineBuf = append(lineBuf, frag...)
						raw = string(lineBuf)
						lineBuf = lineBuf[:0]
					}
					raw = strings.TrimSuffix(raw, "\n")
					raw = strings.TrimSuffix(raw, "\r")
					p.enqueueLine(raw)
				}
			} else if overflow {
				p.discarded.Add(1)
				p.logger.Warn("discarding oversized v6 stderr line", "max_bytes", maxStderrLineBytes)
				overflow = false
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					p.logger.Warn("v6 stderr reader stopped with error", "err", redactError(p.redactor, err))
				}
				return
			}
		}
	}()
	go p.run()
}

func (p *stderrParser) enqueueLine(line string) {
	if isStructuredLine(line) {
		// 结构化帧绝不静默丢账；普通日志仍保持非阻塞满即丢弃。
		// 读协程与 p.run() 独立运行，消费端绝不反阻塞读协程。
		p.structCh <- line
		return
	}
	select {
	case p.logCh <- line:
	default:
		p.discarded.Add(1)
	}
}

func (p *stderrParser) run() {
	defer close(p.done)
	structCh := p.structCh
	logCh := p.logCh
	for structCh != nil || logCh != nil {
		// 始终优先消费唯一的有序结构化通道，绝不与普通日志混排乱序。
		if structCh != nil {
			select {
			case line, ok := <-structCh:
				if !ok {
					structCh = nil
					continue
				}
				p.parseLine(line)
				continue
			default:
			}
		}
		select {
		case line, ok := <-structCh:
			if !ok {
				structCh = nil
				continue
			}
			p.parseLine(line)
		case line, ok := <-logCh:
			if !ok {
				logCh = nil
				continue
			}
			p.parseLine(line)
		}
	}
}

func isStructuredLine(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "user_traffic_snap") ||
		strings.HasPrefix(line, "user_online") ||
		strings.HasPrefix(line, "routing_reload ") ||
		strings.HasPrefix(line, "users_reload") ||
		isDefenseStructuredLine(line)
}

func (p *stderrParser) parseLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	if strings.HasPrefix(line, "user_traffic_snap") {
		p.parseTrafficLine(line)
		return
	}
	if strings.HasPrefix(line, "user_online") {
		p.parseOnlineLine(line)
		return
	}
	if strings.HasPrefix(line, "routing_reload ") {
		select {
		case p.routingAck <- strings.HasPrefix(line, "routing_reload ok=1 "):
		default:
		}
		return
	}
	if strings.HasPrefix(line, "users_reload") {
		p.parseReloadLine(line)
		return
	}
	if line == "defense_reload" || strings.HasPrefix(line, "defense_reload ") {
		p.parseDefenseReloadLine(line)
		return
	}
	if strings.HasPrefix(line, "defense_snap") || strings.HasPrefix(line, "defense_bucket ") {
		p.parseDefenseLine(line)
		return
	}
	p.logger.Debug("v6 child stderr", "line", p.redactor.Redact(line))
}

func (p *stderrParser) parseTrafficLine(line string) {
	if strings.HasPrefix(line, "user_traffic_snap_begin ") {
		if p.traffic != nil {
			p.discardTraffic("nested traffic begin")
		}
		f := &trafficFrameState{valid: true}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_traffic_snap_begin "))
		sourceID, srcOK := "", false
		if ok {
			sourceID, srcOK = parseSourceFields(fields, "seq", "count", "dropped")
		}
		if !ok || !srcOK || !parseUintField(fields, "seq", &f.seq) || !parseUintField(fields, "count", &f.count) || !parseUintField(fields, "dropped", &f.dropped) || f.seq == 0 {
			f.valid = false
		}
		f.sourceID = sourceID
		if f.count > maxTrafficFrameRows {
			f.valid = false
			p.traffic = nil
			return
		}
		f.rows = make([]trafficSnapshotRow, 0, minInt(int(f.count), maxPreallocRows))
		p.traffic = f
		return
	}
	if line == "user_traffic_snap_abort" || strings.HasPrefix(line, "user_traffic_snap_abort ") {
		p.discardTraffic("traffic abort")
		return
	}
	if strings.HasPrefix(line, "user_traffic_snap ") {
		if p.traffic == nil {
			return
		}
		if uint64(len(p.traffic.rows)) >= p.traffic.count {
			p.traffic = nil
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_traffic_snap "))
		row := trafficSnapshotRow{}
		if !ok || !exactFields(fields, "user_id", "gen", "up", "down", "final") || !parseUintField(fields, "user_id", &row.UID) || row.UID == 0 || row.UID > probeWireUID || !parseUintField(fields, "gen", &row.Gen) || !parseUintField(fields, "up", &row.Up) || !parseUintField(fields, "down", &row.Down) {
			p.traffic.valid = false
			return
		}
		var final uint64
		if !parseUintField(fields, "final", &final) || final > 1 {
			p.traffic.valid = false
			return
		}
		row.Final = final == 1
		p.traffic.rows = append(p.traffic.rows, row)
		return
	}
	if strings.HasPrefix(line, "user_traffic_snap_end ") {
		if p.traffic == nil {
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_traffic_snap_end "))
		var seq uint64
		if !ok || !exactFields(fields, "seq") || !parseUintField(fields, "seq", &seq) || seq != p.traffic.seq || len(p.traffic.rows) != int(p.traffic.count) || !p.traffic.valid {
			p.discardTraffic("invalid traffic frame")
			return
		}
		if p.traffic.sourceID != "" {
			if last, seen := p.lastTrafficBySource[p.traffic.sourceID]; seen && seq <= last {
				p.discardTraffic("invalid traffic frame")
				return
			}
			p.lastTrafficBySource[p.traffic.sourceID] = seq
		} else if !p.multiWorker {
			if seq <= p.lastTraffic {
				p.discardTraffic("invalid traffic frame")
				return
			}
			p.lastTraffic = seq
		}
		f := trafficSnapshot{Epoch: p.activeEpoch, Seq: seq, Dropped: p.traffic.dropped, SourceID: p.traffic.sourceID, Rows: append([]trafficSnapshotRow(nil), p.traffic.rows...)}
		p.traffic = nil
		if p.onTraffic != nil {
			p.onTraffic(f)
		}
		return
	}
	if p.traffic != nil {
		p.traffic.valid = false
	}
}

func (p *stderrParser) parseOnlineLine(line string) {
	if strings.HasPrefix(line, "user_online_begin ") {
		if p.online != nil {
			p.discardOnline("nested online begin")
		}
		f := &onlineFrameState{valid: true}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_online_begin "))
		sourceID, srcOK := "", false
		if ok {
			sourceID, srcOK = parseSourceFields(fields, "seq", "users", "devices")
		}
		var users uint64
		if !ok || !srcOK || !parseUintField(fields, "seq", &f.seq) || !parseUintField(fields, "users", &users) || !parseUintField(fields, "devices", &f.devices) || f.seq == 0 {
			f.valid = false
		}
		f.sourceID = sourceID
		f.users = users
		if f.devices > maxOnlineFrameRows {
			f.valid = false
			p.online = nil
			return
		}
		f.rows = make([]onlineSnapshotRow, 0, minInt(int(f.devices), maxPreallocRows))
		p.online = f
		return
	}
	if strings.HasPrefix(line, "user_online ") {
		if p.online == nil {
			return
		}
		if uint64(len(p.online.rows)) >= p.online.devices {
			p.online = nil
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_online "))
		var uid uint64
		var conns uint64
		device, dok := fields["device"]
		source := fields["source"]
		if !ok || !exactFields(fields, "user_id", "device", "conns", "source") || !parseUintField(fields, "user_id", &uid) || !parseUintField(fields, "conns", &conns) || uid == 0 || uid > probeWireUID || conns == 0 || !dok || device == "" || (source != "main" && source != "plain") {
			p.online.valid = false
			return
		}
		p.online.rows = append(p.online.rows, onlineSnapshotRow{UID: int64(uid), Device: device, Conns: int(conns), Source: source})
		return
	}
	if strings.HasPrefix(line, "user_online_end ") {
		if p.online == nil {
			return
		}
		fields, ok := parseFields(strings.TrimPrefix(line, "user_online_end "))
		var seq uint64
		groups := make(map[struct {
			source string
			uid    int64
		}]struct{})
		for _, row := range p.online.rows {
			groups[struct {
				source string
				uid    int64
			}{row.Source, row.UID}] = struct{}{}
		}
		if !ok || !exactFields(fields, "seq") || !parseUintField(fields, "seq", &seq) || seq != p.online.seq || len(p.online.rows) != int(p.online.devices) || uint64(len(groups)) != p.online.users || !p.online.valid {
			p.discardOnline("invalid online frame")
			return
		}
		if p.online.sourceID != "" {
			if last, seen := p.lastOnlineBySource[p.online.sourceID]; seen && seq <= last {
				p.discardOnline("invalid online frame")
				return
			}
			p.lastOnlineBySource[p.online.sourceID] = seq
		} else if !p.multiWorker {
			if seq <= p.lastOnline {
				p.discardOnline("invalid online frame")
				return
			}
			p.lastOnline = seq
		}
		f := onlineSnapshot{Epoch: p.activeEpoch, Seq: seq, SourceID: p.online.sourceID, Rows: append([]onlineSnapshotRow(nil), p.online.rows...)}
		p.online = nil
		if p.onOnline != nil {
			p.onOnline(f)
		}
		return
	}
	if p.online != nil {
		p.online.valid = false
	}
}

func (p *stderrParser) parseReloadLine(line string) {
	fields, ok := parseFields(strings.TrimPrefix(line, "users_reload"))
	if !ok {
		p.logger.Debug("v6 child stderr", "line", p.redactor.Redact(line))
		return
	}
	value, exists := fields["ok"]
	if !exists || (value != "0" && value != "1") {
		p.logger.Debug("v6 child stderr", "line", p.redactor.Redact(line))
		return
	}
	sourceID, srcOK := parseReloadSourceID(fields)
	if !srcOK {
		p.logger.Warn("discarding malformed v6 users_reload line", "line", p.redactor.Redact(line))
		return
	}
	if p.onReload != nil {
		p.onReload(reloadResult{OK: value == "1", Reason: p.redactor.Redact(fields["reason"]), SourceID: sourceID})
	}
}

func (p *stderrParser) discardTraffic(reason string) {
	p.discarded.Add(1)
	p.discardedTraffic.Add(1)
	p.logger.Warn("discarding malformed v6 traffic snapshot", "reason", reason)
	p.traffic = nil
}

func (p *stderrParser) discardOnline(reason string) {
	p.discarded.Add(1)
	p.discardedOnline.Add(1)
	p.logger.Warn("discarding malformed v6 online snapshot", "reason", reason)
	p.online = nil
}

func parseFields(text string) (map[string]string, bool) {
	fields := make(map[string]string)
	text = strings.TrimSpace(text)
	if text == "" {
		return fields, true
	}
	for _, item := range strings.Fields(text) {
		key, value, ok := strings.Cut(item, "=")
		if !ok || key == "" || value == "" {
			return nil, false
		}
		if _, exists := fields[key]; exists {
			return nil, false
		}
		fields[key] = value
	}
	return fields, true
}

func parseUintField(fields map[string]string, key string, out *uint64) bool {
	value, ok := fields[key]
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return false
	}
	*out = n
	return true
}

func exactFields(fields map[string]string, names ...string) bool {
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return false
		}
	}
	return true
}

// parseSourceFields 校验必选字段并允许额外携带最多一个无符号整数来源标识（worker 或 pid）。
func parseSourceFields(fields map[string]string, required ...string) (string, bool) {
	if len(fields) != len(required) && len(fields) != len(required)+1 {
		return "", false
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return "", false
		}
	}
	if len(fields) == len(required) {
		return "", true
	}
	if v, ok := fields["worker"]; ok {
		var n uint64
		if !parseUintField(fields, "worker", &n) {
			return "", false
		}
		return "w:" + v, true
	}
	if v, ok := fields["pid"]; ok {
		var n uint64
		if !parseUintField(fields, "pid", &n) {
			return "", false
		}
		return "p:" + v, true
	}
	return "", false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type noopRedactor struct{}

func (noopRedactor) SetSecrets([]string)       {}
func (noopRedactor) Redact(text string) string { return text }
