package service

import (
	"context"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 告警级别，与 notify 告警中心同值（app 适配器原样转过去）。
const (
	AlertInfo = "info"
	AlertWarn = "warn"
)

// Alert 是一条要进后台告警中心、并发给管理员群组的告警；字段与 notify 的 DefenseAlert 一一对应。
type Alert struct {
	Key, Title, Server, Detail, Advice string
	Severity                           string
	// Trace 是告警中心「溯源」链接的查询串（如 account=<用户 id>），空 = 没有链接
	Trace string
}

// Alerter 把告警记进后台告警中心并排进管理员群组（Telegram；没配群组时只记告警中心、返回 false）。notify 经 app 的适配器满足。
type Alerter interface {
	NotifyAdminsDefense(ctx context.Context, a Alert) (bool, error)
}

// UseAlerter 接上告警出口。
func (s *Service) UseAlerter(a Alerter) { s.alerter = a }

// leakEvent 是 Check 里发现「同一令牌来源 IP 数到了阈值」时留给后台循环的一条记录。
type leakEvent struct {
	hash string
	n    int
	ip   string
}

// noteLeak 在热路径里只做非阻塞入队：同一令牌 24 小时只提一次（Redis 标志），队列满了就丢。
func (s *Service) noteLeak(ctx context.Context, hash, ip string, n int) {
	if s.redis == nil {
		return
	}
	ok, err := s.redis.SetNX(ctx, "guard:tleak:"+hash[:16], 1, distinctWindow).Result()
	if err != nil || !ok {
		return
	}
	select {
	case s.leaks <- leakEvent{hash: hash, n: n, ip: ip}:
	default:
	}
}

// scanTallyMax 是一天里最多记多少个猜链接的来源网络；再多只是「早已告过警」，不再细数。
const scanTallyMax = 5000

// scanTally 数今天（UTC 日）有多少个来源网络因为猜订阅链接被判命中，告警按天一条、数变多了刷新。
type scanTally struct {
	mu      sync.Mutex
	day     int64
	sources map[string]struct{}
	lastIP  string
	alerted int
}

// note 记一个来源（热路径，只动内存）。
func (t *scanTally) note(src, ip string, now time.Time) {
	day := now.Unix() / 86400
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.day != day || t.sources == nil {
		t.day, t.sources, t.alerted = day, map[string]struct{}{}, 0
	}
	if len(t.sources) < scanTallyMax {
		t.sources[src] = struct{}{}
	}
	t.lastIP = ip
}

// pending 返回今天的来源数与最近一个来源 IP；比上次告警时没变多则 ok 为 false。
func (t *scanTally) pending(now time.Time) (day int64, n int, ip string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.day != now.Unix()/86400 || len(t.sources) <= t.alerted {
		return 0, 0, "", false
	}
	return t.day, len(t.sources), t.lastIP, true
}

// done 记下这次告警时的来源数（发送成功之后调）。
func (t *scanTally) done(day int64, n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.day == day && n > t.alerted {
		t.alerted = n
	}
}

// hitVerdict 报告这个结果算不算「命中」（统计与告警都用）：被拦、本应拦、给了假订阅、本应给假订阅。
func hitVerdict(v string) bool {
	return v == VerdictBlocked || v == VerdictChallenged || v == VerdictWouldBlock || v == VerdictHoneypot || v == VerdictWouldHoneypot
}

// checkAlerts 由后台循环定时调：把积下的疑似泄露发出去，再看今天有没有新的猜链接来源、这个小时的命中数有没有到阈值。
func (s *Service) checkAlerts(ctx context.Context) {
	if s.alerter == nil {
		return
	}
	snap := s.snap.Load()
drain:
	for {
		select {
		case l := <-s.leaks:
			s.send(ctx, Alert{
				Key:      "guard-leak:" + l.hash[:16] + ":" + strconv.FormatInt(s.clock().Unix()/86400, 10),
				Title:    "订阅疑似泄露",
				Server:   "订阅防御",
				Detail:   "一份订阅 24 小时内换了 " + strconv.Itoa(l.n) + " 个来源 IP（令牌指纹 " + l.hash[:12] + "，最近一次来自 " + l.ip + "）",
				Advice:   "到「安全 › 待处理 › 溯源」用令牌指纹找到这份订阅，确认后给用户换链接。",
				Severity: AlertWarn,
			})
		default:
			break drain
		}
	}
	if day, n, ip, ok := s.scans.pending(s.clock()); ok {
		if s.send(ctx, Alert{
			Key:      "guard-scan:" + strconv.FormatInt(day, 10),
			Title:    "有来源在猜订阅链接",
			Server:   "订阅防御",
			Detail:   "今天（UTC）已有 " + strconv.Itoa(n) + " 个来源网络短时间内试了多个不存在的订阅链接，最近一个来自 " + ip,
			Advice:   "处置方式是「拦截」时它们已被拦下；可到「安全 › 防御 › 订阅」看命中原因，确认是扫描后把来源加入拦截名单。",
			Severity: AlertInfo,
		}) {
			s.scans.done(day, n)
		}
	}
	s.sendListHits(ctx)
	s.sendCloudPulls(ctx)
	if snap.alertHitsPerHour <= 0 {
		return
	}
	hour := s.clock().Truncate(time.Hour).Unix()
	s.mu.Lock()
	hits := s.hits[hour]
	for h := range s.hits {
		if h < hour-3600 {
			delete(s.hits, h)
		}
	}
	// 后台循环每 10 秒检查一次：同一小时只在第一次过线、以及命中数翻倍时再告，免得告警次数被刷成几百
	due := hits >= int64(snap.alertHitsPerHour) && (s.surgeHour != hour || hits >= 2*s.surgeHits)
	s.mu.Unlock()
	if due {
		sent := s.send(ctx, Alert{
			Key:      "guard-surge:" + strconv.FormatInt(hour, 10),
			Title:    "订阅防御命中数突增",
			Server:   "订阅防御",
			Detail:   "这个小时已有 " + strconv.FormatInt(hits, 10) + " 次请求命中防御规则（告警线 " + strconv.Itoa(snap.alertHitsPerHour) + "）",
			Advice:   "到「安全 › 防御 › 订阅」看命中原因和来源；确认是扫描后可把来源加入拦截名单。",
			Severity: AlertWarn,
		})
		if sent {
			s.mu.Lock()
			s.surgeHour, s.surgeHits = hour, hits
			s.mu.Unlock()
		}
	}
}

// send 发一条告警，返回有没有记下（告警中心写成功即算，不看群组配没配）。
func (s *Service) send(ctx context.Context, a Alert) bool {
	if _, err := s.alerter.NotifyAdminsDefense(ctx, a); err != nil {
		plog.From(ctx).Warn("防御告警发送失败", zap.String("key", a.Key), zap.Error(err))
		return false
	}
	return true
}
