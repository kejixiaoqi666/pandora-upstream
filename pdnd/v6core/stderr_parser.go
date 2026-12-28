package v6core

import (
	"bufio"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
)

const (
	stderrQueueSize            = 16384
	maxTrafficFrameRows uint64 = 8192
	maxOnlineFrameRows  uint64 = 16384
	maxPreallocRows            = 4096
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
	OK     bool
	Reason string
}

// stderrParser owns no engine mutex. The reader only transfers lines, while
// this parser validates complete frames before invoking callbacks.
type stderrParser struct {
	lines       chan string
	priority    chan string
	activeEpoch uint64
	redactor    Redactor
	logger      *slog.Logger
	onTraffic   func(trafficSnapshot)
	onOnline    func(onlineSnapshot)
	onReload    func(reloadResult)
	traffic             *trafficFrameState
	online              *onlineFrameState
	multiWorker         bool
	lastTraffic         uint64
	lastOnline          uint64
	lastTrafficBySource map[string]uint64
	lastOnlineBySource  map[string]uint64
	discarded           atomic.Uint64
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
		lines: make(chan string, stderrQueueSize), priority: make(chan string, 1024), activeEpoch: epoch, redactor: redactor, logger: logger,
		onTraffic: onTraffic, onOnline: onOnline, onReload: onReload,
		multiWorker:         multiWorker,
		lastTrafficBySource: make(map[string]uint64),
		lastOnlineBySource:  make(map[string]uint64),
		done:                make(chan struct{}),
	}
	return p
}

// start attaches an OS stderr reader. ReadLine never waits for the parser.
func (p *stderrParser) start(reader io.ReadCloser) {
	go func() {
		defer reader.Close()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSuffix(scanner.Text(), "\r")
			select {
			case p.lines <- line:
			default:
				if isStructuredLine(line) {
					select {
					case p.priority <- line:
					default:
						p.discarded.Add(1)
					}
				} else {
					p.discarded.Add(1)
				}
			}
		}
		close(p.lines)
	}()
	go p.run()
}

func (p *stderrParser) run() {
	defer close(p.done)
	for {
		// Drain already queued ordinary lines first so priority delivery does
		// not reorder the rows of a structured frame behind older log lines.
		select {
		case line, ok := <-p.lines:
			if !ok {
				for {
					select {
					case line := <-p.priority:
						p.parseLine(line)
					default:
						return
					}
				}
			}
			p.parseLine(line)
			continue
		default:
		}
		select {
		case line := <-p.priority:
			p.parseLine(line)
		case line, ok := <-p.lines:
			if !ok {
				for {
					select {
					case line := <-p.priority:
						p.parseLine(line)
					default:
						return
					}
				}
			}
			p.parseLine(line)
		}
	}
}

func isStructuredLine(line string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, "user_traffic_snap") || strings.HasPrefix(line, "user_online") || strings.HasPrefix(line, "users_reload")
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
	if strings.HasPrefix(line, "users_reload") {
		p.parseReloadLine(line)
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
		if !ok || !exactFields(fields, "user_id", "gen", "up", "down", "final") || !parseUintField(fields, "user_id", &row.UID) || row.UID > uint64(^uint64(0)>>1) || !parseUintField(fields, "gen", &row.Gen) || !parseUintField(fields, "up", &row.Up) || !parseUintField(fields, "down", &row.Down) {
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
		if !ok || !exactFields(fields, "user_id", "device", "conns", "source") || !parseUintField(fields, "user_id", &uid) || !parseUintField(fields, "conns", &conns) || uid > uint64(^uint64(0)>>1) || conns == 0 || !dok || device == "" || (source != "main" && source != "plain") {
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
	if p.onReload != nil {
		p.onReload(reloadResult{OK: value == "1", Reason: p.redactor.Redact(fields["reason"])})
	}
}

func (p *stderrParser) discardTraffic(reason string) {
	p.discarded.Add(1)
	p.logger.Warn("discarding malformed v6 traffic snapshot", "reason", reason)
	p.traffic = nil
}

func (p *stderrParser) discardOnline(reason string) {
	p.discarded.Add(1)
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
