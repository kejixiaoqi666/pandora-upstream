package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 节奏：正常时按 every 跑，上一次失败时按 retry 跑（尽快确认是不是真坏了）。
type cadence struct{ every, retry time.Duration }

var (
	cadControl   = cadence{time.Minute, time.Minute}
	cadHTTP      = cadence{2 * time.Minute, time.Minute}
	cadHeartbeat = cadence{time.Minute, time.Minute}
	cadSub       = cadence{time.Hour, 5 * time.Minute}
	cadNodes     = cadence{30 * time.Minute, 5 * time.Minute}
	cadWatch     = cadence{time.Minute, time.Minute}           // 读面板机报来的放量名单
	cadWatchRun  = cadence{2 * time.Minute, 2 * time.Minute}   // 名单上的节点多久测一轮
	cadRelease   = cadence{15 * time.Minute, 15 * time.Minute} // 读发版兜底的结论（release-watch.yml 每小时一次）
)

type monitor struct {
	cfg    *Config
	p      *prober
	n      *notifier
	mih    *mihomoRunner
	now    func() time.Time
	mu     sync.Mutex // 守 st、due 与 nodes
	st     *store
	due    map[string]time.Time // 每项下次什么时候跑
	scrub  *strings.Replacer
	nodes  []map[string]any // 最近一次拉到的、node_subscription 那条订阅的节点
	nodeMu sync.Mutex       // 节点测试一次只跑一轮
	// 最近一次新鲜心跳里的变更标记：maint 非空时，页面、证书、订阅、节点与心跳本身变坏不记不推（升级本来就会停服、
	// 节点重连），健康闸照推。只信 heartbeatLate 以内的心跳，生产机失联照报。
	maint   string
	maintAt time.Time
}

// quietInMaint 是变更进行中不记坏结论的检查种类。
var quietInMaint = map[string]bool{"http": true, "cert": true, "sub": true, "node": true, "heartbeat": true}

func newMonitor(cfg *Config) (*monitor, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	var pairs []string
	for _, s := range cfg.secrets() {
		if len(s) >= 8 {
			pairs = append(pairs, s, "[已抹掉]")
		}
	}
	client := newHTTPClient()
	m := &monitor{
		cfg: cfg, now: time.Now,
		n:     &notifier{cfg: cfg, client: client},
		mih:   &mihomoRunner{bin: cfg.Mihomo, dir: filepath.Join(cfg.DataDir, "mihomo")},
		st:    loadStore(cfg.DataDir),
		due:   map[string]time.Time{},
		scrub: strings.NewReplacer(pairs...),
	}
	m.p = &prober{cfg: cfg, client: client, now: m.now}
	m.st.retain(cfg.configuredKeys(), "http", "cert", "sub", "hook", "dispatch")
	return m, nil
}

// record 记下一批结论（先抹掉秘密），排推送、落盘、推送。
func (m *monitor) record(ctx context.Context, rs []result) {
	for i := range rs {
		rs[i].Message = m.scrub.Replace(rs[i].Message)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.maint != "" && now.Sub(m.maintAt) <= heartbeatLate {
		rs = slices.DeleteFunc(rs, func(r result) bool {
			if quietInMaint[r.Kind] && r.State == stateDown {
				log.Printf("变更进行中（%s），不记 %s：%s", m.maint, r.Key, r.Message)
				return true
			}
			return false
		})
	}
	cs := m.st.apply(now, rs)
	m.n.queue(m.st, now, cs)
	if len(m.st.Outbox) > 0 {
		if left := m.n.flush(ctx, m.st, now); left > 0 {
			log.Printf("还有 %d 条告警没推送成功，下一轮重试", left)
		}
	}
	for _, c := range cs {
		log.Printf("%s %s → %s：%s", c.Check, c.Previous, c.State, c.Message)
	}
	if err := m.st.save(); err != nil {
		log.Printf("状态写盘失败：%v", err)
	}
}

func (m *monitor) isDue(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.due[key]
	return !ok || !now.Before(t)
}

func (m *monitor) schedule(key string, cad cadence, now time.Time, failing bool) {
	d := cad.every
	if failing {
		d = cad.retry
	}
	m.mu.Lock()
	m.due[key] = now.Add(d)
	m.mu.Unlock()
}

func (m *monitor) checkState(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cs := m.st.Checks[key]; cs != nil {
		return cs.State
	}
	return stateUnknown
}

// tick 跑这一刻到期的各项。探测站自己出不了网时只记 control，其余这一轮不跑、不计失败。
func (m *monitor) tick(ctx context.Context) {
	now := m.now()
	if m.isDue("control", now) || m.checkState("control") != stateOK {
		r := m.p.control(ctx)
		m.record(ctx, []result{r})
		m.schedule("control", cadControl, now, r.State != stateOK)
		if r.State != stateOK {
			return
		}
	}
	var rs []result
	// 心跳先读：它带的变更标记决定这一轮别的坏结论记不记
	if m.cfg.HeartbeatBase != "" && m.isDue("heartbeat", now) {
		r, b := m.p.heartbeatCheck(ctx)
		rs = append(rs, r)
		m.mu.Lock()
		m.maint, m.maintAt = b.Maint, b.ReceivedAt
		// 心跳已经是异常（之前推过）时问题集合又变了：再推一次，值班才知道有新问题。变更进行中心跳异常本来就不推，这里也不推；
		// 同一组问题持续不变不重复推。旧版巡检不带摘要时 Digest 为空，照旧只在翻转时推
		// 变更进行中不记摘要：期间冒出、结束后还在的问题，结束后照样推
		if r.State == stateDown && b.Status == "alert" && !b.GateOnly && b.Digest != "" && b.Maint == "" {
			prev := m.st.Checks["heartbeat"]
			if prev != nil && prev.State == stateDown && m.st.HbDigest != "" && m.st.HbDigest != b.Digest {
				c := change{Check: "heartbeat", Kind: "heartbeat", Name: r.Name, State: stateDown, Previous: stateDown, Since: now,
					Message: fmt.Sprintf("生产机内部巡检的问题变了，现在 %d 个（详情用 check.sh 看）", b.Problems)}
				m.st.Events = append(m.st.Events, c)
				m.n.queue(m.st, now, []change{c})
			}
			m.st.HbDigest = b.Digest
		} else if r.State == stateOK {
			m.st.HbDigest = ""
		}
		if now.Sub(b.ReceivedAt) <= heartbeatLate && !b.ReceivedAt.After(now) {
			m.st.recordSamples(b.Samples, now)
		}
		// 心跳带来 24 小时内没报过的报错标签：推一条 errors 告警，值班插件据此开一次报错分组（不叫醒值班线程）。
		// 不走 apply：它不是有好坏状态的一项检查，推完就算
		if fresh := m.st.wakeErrors(now, b.Errs); len(fresh) > 0 {
			c := change{Check: "errors", Kind: "errors", Name: "新报错", State: stateDown, Previous: stateOK, Since: now, Message: strings.Join(fresh, ",")}
			m.st.Events = append(m.st.Events, c)
			m.n.queue(m.st, now, []change{c})
		}
		// 心跳带来没推过的收轮版本：推一条 round 告警，值班插件开一次性值班线程照 release skill 第 4 节通知改动的线程。
		// 面板机自己推进节点轮次，收轮时没有别的线程在等；同 errors，只有 down、没有恢复
		if b.Round != "" && b.Round != m.st.RoundWoken {
			m.st.RoundWoken = b.Round
			c := change{Check: "round", Kind: "round", Name: "节点轮次收轮", State: stateDown, Previous: stateOK, Since: now,
				Message: "节点端 " + b.Round + " 已升完、收轮（值班：照 release skill 第 4 节「通知改动的线程」通知并 notify_user）"}
			m.st.Events = append(m.st.Events, c)
			m.n.queue(m.st, now, []change{c})
		}
		// 面板升级结果与发布冻结：message 保留心跳原值。同 round，只有 down、没有恢复。
		if strings.HasSuffix(b.Upgrade, ",stuck") {
			if parts := pullStuckRe.FindStringSubmatch(b.Upgrade); parts != nil && now.Sub(b.ReceivedAt) <= heartbeatLate && !b.ReceivedAt.After(now) {
				if b.Upgrade != m.st.UpgradeWoken {
					m.st.UpgradeWoken = b.Upgrade
					w := "stuck:" + parts[1]
					c := change{Check: "release", Kind: "release", Name: "发版兜底", State: stateDown, Previous: stateOK, Since: now, Message: w}
					m.st.Events = append(m.st.Events, c)
					m.n.queue(m.st, now, []change{c})
				}
			}
		} else if b.Upgrade != "" && b.Upgrade != m.st.UpgradeWoken {
			m.st.UpgradeWoken = b.Upgrade
			c := change{Check: "upgrade", Kind: "upgrade", Name: "面板升级结果", State: stateDown, Previous: stateOK, Since: now, Message: b.Upgrade}
			m.st.Events = append(m.st.Events, c)
			m.n.queue(m.st, now, []change{c})
		}
		if b.Freeze != m.st.FreezeWoken && !b.ReceivedAt.IsZero() {
			m.st.FreezeWoken = b.Freeze
			if b.Freeze != "" {
				c := change{Check: "freeze", Kind: "freeze", Name: "面板发布冻结", State: stateDown, Previous: stateOK, Since: now, Message: b.Freeze}
				m.st.Events = append(m.st.Events, c)
				m.n.queue(m.st, now, []change{c})
			}
		}
		m.mu.Unlock()
		if g, ok := gateResult(b, m.checkState("gate")); ok {
			rs = append(rs, g)
		}
		m.schedule("heartbeat", cadHeartbeat, now, false)
	}
	for _, t := range m.cfg.HTTP {
		key := "http:" + t.Name
		if !m.isDue(key, now) {
			continue
		}
		r, cert := m.p.httpCheck(ctx, t)
		rs = append(rs, r)
		if cert != nil {
			rs = append(rs, *cert)
		}
		m.schedule(key, cadHTTP, now, r.State != stateOK)
	}
	for _, s := range m.cfg.Subscriptions {
		key := "sub:" + s.Name
		if !m.isDue(key, now) {
			continue
		}
		r, proxies := m.p.subCheck(ctx, s)
		rs = append(rs, r)
		m.schedule(key, cadSub, now, r.State != stateOK)
		if s.Name == m.cfg.NodeSubscription && r.State == stateOK {
			m.mu.Lock()
			m.nodes = proxies
			m.mu.Unlock()
		}
	}
	// 值班入口与备用入口互相体检（见 hook.go）：变更进行中照查（入口断了与生产变更无关）
	for _, h := range m.cfg.hooks() {
		if m.isDue(h.key, now) {
			r := m.p.hookCheck(ctx, h)
			rs = append(rs, r)
			m.schedule(h.key, cadHook, now, r.State != stateOK)
		}
	}
	// 发版兜底的时钟（GitHub 的 schedule 落不下来，见 dispatch.go）：变更进行中照触发
	if m.cfg.DispatchToken != "" && m.isDue("dispatch", now) {
		r := m.p.dispatchCheck(ctx)
		rs = append(rs, r)
		m.schedule("dispatch", cadDispatch, now, r.State != stateOK)
	}
	if len(rs) > 0 {
		m.record(ctx, rs)
	}
	if m.cfg.ReleaseRepo != "" && m.isDue("release", now) {
		m.schedule("release", cadRelease, now, false)
		m.checkRelease(ctx, now)
	}
	if m.cfg.NodeSubscription != "" && m.cfg.HeartbeatBase != "" && m.isDue("watch", now) {
		m.schedule("watch", cadWatch, now, false)
		m.runWatched(ctx, now)
	}
	if m.cfg.NodeSubscription != "" && m.isDue("nodes", now) {
		m.mu.Lock()
		proxies := m.nodes
		m.mu.Unlock()
		// 节点测一轮要几十秒，放到后台跑，不拖住页面与心跳；上一轮没跑完就不开新的
		if proxies != nil && m.nodeMu.TryLock() {
			m.schedule("nodes", cadNodes, now, false)
			go func() {
				defer m.nodeMu.Unlock()
				m.schedule("nodes", cadNodes, m.now(), m.runNodes(ctx, proxies))
			}()
		}
	}
}

// runNodes 测一轮节点，返回有没有不通的。
func (m *monitor) runNodes(ctx context.Context, all []map[string]any) bool {
	var proxies []map[string]any
	for _, px := range all {
		if name, _ := px["name"].(string); m.cfg.wantNode(name) {
			proxies = append(proxies, px)
		}
	}
	got, err := m.mih.testNodes(ctx, proxies, m.cfg.NodeTestURL)
	if err == nil {
		m.reportSamples(ctx, got, m.now())
	}
	if err != nil {
		m.record(ctx, []result{{Key: "mihomo", Kind: "mihomo", Name: "节点测试程序（mihomo）", State: stateDown, Message: err.Error(), Need: 2}})
		return true
	}
	rs := []result{{Key: "mihomo", Kind: "mihomo", Name: "节点测试程序（mihomo）", State: stateOK}}
	keep := map[string]bool{}
	failing := false
	for _, px := range proxies {
		name, _ := px["name"].(string)
		key := "node:" + name
		keep[key] = true
		r := result{Key: key, Kind: "node", Name: "节点 " + name, State: stateOK, Message: "通", Need: 2, QuietUntilOK: true}
		if msg := got[name]; msg != "" {
			r.State, r.Message, failing = stateDown, msg, true
		}
		rs = append(rs, r)
	}
	m.mu.Lock()
	m.st.retain(keep, "node")
	m.mu.Unlock()
	m.record(ctx, rs)
	return failing
}

// 放量时每轮现取订阅，不能拿一小时前的 UUID 判新版。刷新失败也不再用旧缓存上报普通探测。
func (m *monitor) freshNodes(ctx context.Context) []map[string]any {
	for _, s := range m.cfg.Subscriptions {
		if s.Name == m.cfg.NodeSubscription {
			r, nodes := m.p.subCheck(ctx, s)
			if r.State != stateOK {
				nodes = nil
			}
			m.mu.Lock()
			m.nodes = nodes
			m.mu.Unlock()
			return nodes
		}
	}
	return nil
}

// runWatched：节点放量期间，面板机报来的、刚升过的节点每 2 分钟真连一轮，结果只报给心跳接收端（node-round.sh 据此判
// 「升前通、升后连续两次不通」），不进状态页、不推送：平时 30 分钟一轮的节点检查照旧管告警。
func (m *monitor) runWatched(ctx context.Context, now time.Time) {
	names, err := m.p.watchList(ctx)
	if err != nil || len(names) == 0 || !m.isDue("watchrun", now) {
		return
	}
	if !m.nodeMu.TryLock() {
		return
	}
	m.schedule("watchrun", cadWatchRun, now, false)
	go func() {
		defer m.nodeMu.Unlock()
		proxies := m.cfg.pickWatched(m.freshNodes(ctx), names)
		if len(proxies) == 0 {
			return
		}
		got, err := m.mih.testNodes(ctx, proxies, m.cfg.NodeTestURL)
		if err != nil {
			log.Printf("放量名单上的节点没测成：%v", err)
			return
		}
		m.reportSamples(ctx, got, m.now(), names...)
	}()
}

func runMonitor() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	m, err := newMonitor(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{Addr: "0.0.0.0:" + port, Handler: m.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("状态页监听失败：%v", err)
		}
	}()
	log.Printf("探测站启动：%d 个页面、%d 条订阅、心跳%s、节点%s", len(cfg.HTTP), len(cfg.Subscriptions),
		onOff(cfg.HeartbeatBase != ""), onOff(cfg.NodeSubscription != ""))
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return srv.Shutdown(shut)
		case <-t.C:
		}
	}
}

func onOff(b bool) string {
	if b {
		return "开"
	}
	return "关"
}
