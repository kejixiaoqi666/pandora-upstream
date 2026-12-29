package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 系统状态里「没有报错、只是生意停了」的两项：业务指标（成交、注册、订阅拉取比平常少得反常）与支付渠道连通（定时测一次）。
// 支付渠道悄悄失效时既不报错也不积压回调，只表现为没有成交；这两项从两头抓它：连通测试抓渠道本身挂了，业务指标抓其余所有原因。

// 成交空档：拿近 14 天在线收款里「相邻两笔最长隔了多久」当这个站点自己最安静时的样子（夜里、周末都在里面）。
// 现在距上一笔超过它就算反常（warn，只在系统状态页显示）；超过它的 1.5 倍、且至少 12 小时才判不可用、进告警中心，最多等 48 小时。
// 14 天里不到 14 笔（平均一天不到一笔）节奏太稀，空档本来就长，不判断。
const (
	paidBaseline      = 14 * 24 * time.Hour
	paidMinBaseline   = 14
	paidWarnFloor     = 6 * time.Hour
	paidDownFloor     = 12 * time.Hour
	paidDownCap       = 48 * time.Hour
	paidDownGapFactor = 1.5
)

// 注册与订阅拉取：最近 6 小时和前 6 天同一个 6 小时比（同一钟点比，不受白天夜里的起伏影响），基准取 6 天的中位数（一天搞活动冲高不抬基准）。
// 不到基准的一半为 warn，不到五分之一判不可用。基准太小时随机起伏就能差一半，不判断：注册中位数不到 10、拉取不到 100。
// 拉取日志的保留期下限是 7 天，6 天前那一段（最早到 6 天 6 小时前）总读得到。
const (
	trendWindow        = 6 * time.Hour
	trendDays          = 6
	trendWarnPercent   = 50
	trendDownPercent   = 20
	signupMinBaseline  = 10
	fetchMinBaseline   = 100
	paymentPingEvery   = time.Hour
	paymentPingRecheck = 5 * time.Minute
)

// businessComponent 看成交空档、注册与订阅拉取的走势，取最坏的一项；读不到的一项跳过，全读不到为 unknown。
// 请求被调用方取消（管理员离开系统状态页）时读失败不记 warn：这一轮的结果没人看，也不是依赖故障。
func (s *Service) businessComponent(ctx context.Context, now time.Time) Component {
	c := Component{Key: "business_activity", State: StateOK, Metrics: map[string]any{}}
	var problems, failed []string
	worse := func(state, msg string) {
		if state == StateDown || c.State == StateOK {
			c.State = state
		}
		problems = append(problems, msg)
	}

	if r, err := s.deps.Payments.OnlinePaymentRhythm(ctx, now.Add(-paidBaseline), now); err != nil {
		if !errs.IsCanceled(ctx, err) {
			plog.From(ctx).Warn("读取成交节奏失败", zap.Error(err))
		}
		failed = append(failed, "成交")
	} else {
		c.Metrics["paid_14d"] = r.Count
		c.Metrics["paid_last_hours"] = nil
		if r.LastAt != nil {
			c.Metrics["paid_last_hours"] = int(max(0, now.Sub(*r.LastAt)) / time.Hour)
		}
		if state, msg := judgePaidGap(r, now); state != StateOK {
			worse(state, msg)
		}
	}

	for _, t := range []struct {
		name, metric string
		min          int64
		read         func(context.Context, time.Time, time.Duration, int) ([]int64, error)
	}{
		{"注册", "signups", signupMinBaseline, s.deps.Users.SignupWindows},
		{"订阅拉取", "pulls", fetchMinBaseline, s.deps.Subscriptions.FetchWindows},
	} {
		counts, err := t.read(ctx, now, trendWindow, trendDays)
		if err != nil || len(counts) != trendDays+1 {
			if !errs.IsCanceled(ctx, err) {
				plog.From(ctx).Warn("读取业务走势失败", zap.String("metric", t.metric), zap.Error(err))
			}
			failed = append(failed, t.name)
			continue
		}
		cur, base := counts[0], median(counts[1:])
		c.Metrics[t.metric+"_6h"] = cur
		c.Metrics[t.metric+"_typical"] = base
		if state, msg := judgeTrend(t.name, cur, base, t.min); state != StateOK {
			worse(state, msg)
		}
	}

	if len(failed) == 3 {
		return Component{Key: "business_activity", State: StateUnknown, Metrics: map[string]any{}, Message: "读不到成交、注册与订阅拉取记录"}
	}
	// 有一项读不到时不知道它是不是还在出问题：没有别的项判了不可用，就按 unknown 报（unknown 不自动收口，
	// 免得上一轮报了「拉取骤降」、这一轮只是拉取读超时，告警就被当成恢复关掉）；读到的几项照样列出。
	if len(failed) > 0 {
		problems = append(problems, "读不到"+strings.Join(failed, "、")+"记录")
		if c.State != StateDown {
			c.State = StateUnknown
		}
	}
	c.Message = strings.Join(problems, "；")
	return c
}

// judgePaidGap 判断现在距上一笔在线收款的空档是否反常（规则见 paidBaseline 一组常量）。
func judgePaidGap(r paymentsvc.PaymentRhythm, now time.Time) (string, string) {
	if r.Count < paidMinBaseline || r.LastAt == nil {
		return StateOK, ""
	}
	gap := now.Sub(*r.LastAt)
	down := min(paidDownCap, max(paidDownFloor, time.Duration(float64(r.MaxGap)*paidDownGapFactor)))
	warn := min(down, max(paidWarnFloor, r.MaxGap))
	hours := func(d time.Duration) int { return int(d / time.Hour) }
	switch {
	case gap >= down:
		return StateDown, fmt.Sprintf("在线支付已经 %d 小时没有成交（近 14 天最长空档 %d 小时），检查支付渠道能不能付款、回调有没有到", hours(gap), hours(r.MaxGap))
	case gap >= warn:
		return StateWarn, fmt.Sprintf("在线支付 %d 小时没有成交，比近 14 天最长空档（%d 小时）还久", hours(gap), hours(r.MaxGap))
	}
	return StateOK, ""
}

// judgeTrend 判断最近 6 小时比前几天同一时段的中位数少了多少（规则见 trendWindow 一组常量）。
func judgeTrend(name string, cur, base, minBase int64) (string, string) {
	if base < minBase {
		return StateOK, ""
	}
	msg := fmt.Sprintf("最近 6 小时%s %d 次，前几天同一时段一般 %d 次", name, cur, base)
	switch {
	case cur*100 < base*trendDownPercent:
		return StateDown, msg + "，骤降，检查" + name + "入口"
	case cur*100 < base*trendWarnPercent:
		return StateWarn, msg
	}
	return StateOK, ""
}

// median 取中位数（偶数个取中间两个的平均，向下取整）；不改入参。
func median(v []int64) int64 {
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// paymentPings 是最近一次支付渠道定时连通测试的结果（进程内）。只有 serve 的告警循环写（EvaluateSystemAlerts），系统状态页只读。
// 连续没连通的次数由 payment 记（它据此在选渠道里暂停渠道），这里只存它回的那一份，不另外计数。
type paymentPings struct {
	mu      sync.Mutex
	at      time.Time // 最近一次测完的时刻；零值 = 还没测过
	results []paymentsvc.ProviderPing
}

// refreshPaymentPings 到点就把收新单的在线渠道测一遍：平常每小时一次；上一次有渠道没连通时，下一轮（5 分钟后）就复测，
// 连续两次没连通才判不可用（payment 同时在选渠道里暂停它），一次网络抖动不进告警。读渠道列表失败只记日志，下一轮再试。
func (s *Service) refreshPaymentPings(ctx context.Context, now time.Time) {
	p := &s.pings
	p.mu.Lock()
	failing := slices.ContainsFunc(p.results, func(r paymentsvc.ProviderPing) bool { return !r.OK })
	due := p.at.IsZero() || now.Sub(p.at) >= paymentPingEvery || (failing && now.Sub(p.at) >= paymentPingRecheck)
	p.mu.Unlock()
	if !due {
		return
	}
	res, err := s.deps.Payments.PingAcceptingProviders(ctx)
	if ctx.Err() != nil {
		return // 停机时被取消的测试不算没连通，也不推迟下一次
	}
	if err != nil {
		plog.From(ctx).Warn("支付渠道定时连通测试失败", zap.Error(err))
		return
	}
	for _, r := range res {
		if !r.OK {
			plog.From(ctx).Warn("支付渠道连不通", zap.String("provider", r.Code), zap.String("reason", r.Reason), zap.Int("times", r.Fails))
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at, p.results = now, res
}

// paymentChannelsComponent 由最近一次定时测试派生：某个渠道连续两次没连通为 down、刚没连通一次为 warn；
// 还没测过为 unknown；没有收新单的在线渠道为 ok（只收线下款是正常的配置）。
func (s *Service) paymentChannelsComponent(now time.Time) Component {
	p := &s.pings
	p.mu.Lock()
	defer p.mu.Unlock()
	c := Component{Key: "payment_channels", State: StateUnknown, Metrics: map[string]any{}}
	if p.at.IsZero() {
		c.Message = "还没有测过（面板启动后一分钟内测第一次，之后每小时一次）"
		return c
	}
	var down, warn []string
	list := make([]map[string]any, 0, len(p.results))
	for _, r := range p.results {
		list = append(list, map[string]any{"code": r.Code, "name": r.DisplayName, "ok": r.OK, "reason": r.Reason, "latency_ms": r.Latency.Milliseconds()})
		if r.OK {
			continue
		}
		what := fmt.Sprintf("%s（%s）", r.DisplayName, r.Reason)
		if r.Fails >= paymentsvc.PingDownAfter {
			down = append(down, what)
		} else {
			warn = append(warn, what)
		}
	}
	c.Metrics["providers"] = len(p.results)
	c.Metrics["failed"] = len(down) + len(warn)
	c.Metrics["last_run_minutes"] = int(max(0, now.Sub(p.at)) / time.Minute)
	c.Metrics["results"] = list
	switch {
	case len(down) > 0:
		c.State, c.Message = StateDown, "支付渠道连不通（连续两次）："+strings.Join(down, "、")
		if len(warn) > 0 {
			c.Message += "；另有刚没连通一次、5 分钟后复测的：" + strings.Join(warn, "、")
		}
	case len(warn) > 0:
		c.State, c.Message = StateWarn, "支付渠道刚才没连通，5 分钟后复测："+strings.Join(warn, "、")
	default:
		c.State = StateOK
	}
	return c
}
