package service

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 云厂商来源告警：阿里云 / 腾讯云 / 华为云机房的地址真拉到了订阅（订阅入口下发成功后报 NotePulled）、却没命中任何规则（不是聊天软件的链接预览、不在名单里、
// 也没被别的规则拦下）时提醒管理员。正常客户端很少从这三家机房拉订阅，常见的是聊天软件预览抓取（已识别、照拦、只记日志），
// 剩下的多半是有人在云服务器上测活或转卖，值得人看一眼。同一 IP 同一天只告一次，一天最多逐个告 listHitDayMax 个。

// cloudVendors 是（AS 名里的词，厂商名）。按「词」匹配：AS 名以非字母数字切开，词等于或以它开头。
var cloudVendors = []struct{ word, name string }{
	{"ALIBABA", "阿里云"},
	{"ALICLOUD", "阿里云"},
	{"ALIYUN", "阿里云"},
	{"TENCENT", "腾讯云"},
	{"QCLOUD", "腾讯云"},
	{"HWCSNET", "华为云"},
	{"HUAWEI", "华为云"},
}

// cloudVendor 从 AS 名认出阿里云 / 腾讯云 / 华为云；认不出返回空串。
func cloudVendor(asName string) string {
	words := strings.FieldsFunc(strings.ToUpper(asName), func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
	for _, w := range words {
		for _, v := range cloudVendors {
			if strings.HasPrefix(w, v.word) {
				return v.name
			}
		}
	}
	return ""
}

// cloudPullQueue 是待归类来源队列的容量；cloudPullBatch 是告警循环每趟最多归类几个（其余这趟丢掉，宁可少告）。
// cloudPendingMax 是「判定放行了、还在等下发结果」的候选上限（满了新的就丢，宁可少告）；
// 超过 cloudPendingTTL 还没等到下发的候选作废（拉取失败、连接断了都会这样）。
const (
	cloudPullQueue  = 1024
	cloudPullBatch  = 256
	cloudPendingMax = 4096
	cloudPendingTTL = time.Minute
)

// cloudCand 是一次判定放行、没命中规则的拉取，等订阅入口报告是否真下发了订阅。
type cloudCand struct {
	addr       netip.Addr
	cl         ipintel.Class
	classified bool // 判定时已经归过类（开了机房 / 扫描器拦截或风险评分），下发后直接用 cl
	at         time.Time
}

// cloudPendingSet 按「来源 IP + 令牌哈希」存候选；零值可用。
type cloudPendingSet struct {
	mu sync.Mutex
	m  map[string]cloudCand
}

func (p *cloudPendingSet) put(key string, c cloudCand) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]cloudCand{}
	}
	if _, ok := p.m[key]; !ok && len(p.m) >= cloudPendingMax {
		p.pruneLocked(c.at)
		if len(p.m) >= cloudPendingMax {
			return
		}
	}
	p.m[key] = c
}

// take 取走候选；过期的当作没有。
func (p *cloudPendingSet) take(key string, now time.Time) (cloudCand, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.m[key]
	if !ok {
		return cloudCand{}, false
	}
	delete(p.m, key)
	return c, now.Sub(c.at) <= cloudPendingTTL
}

func (p *cloudPendingSet) sweep(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked(now)
}

func (p *cloudPendingSet) pruneLocked(now time.Time) {
	for k, c := range p.m {
		if now.Sub(c.at) > cloudPendingTTL {
			delete(p.m, k)
		}
	}
}

func cloudPendingKey(ip, hash string) string { return ip + "|" + hash }

// markCloudPull 在订阅热路径里登记一次「放行了、没命中规则」的拉取，只记候选、不归类，等 NotePulled 确认下发。
func (s *Service) markCloudPull(lc *lazyClass, ip, hash string) {
	if s.class == nil || s.alerter == nil || !lc.addr.IsValid() {
		return
	}
	s.cloudPending.put(cloudPendingKey(ip, hash), cloudCand{addr: lc.addr, cl: lc.cl, classified: lc.done, at: s.clock()})
}

// NotePulled 由订阅入口在真把订阅下发出去（200 / 304）之后调：这次拉取若是判定时记下的候选，就进云厂商来源计数。
// 判定时已经归过类就直接用，不多花；没归过类只非阻塞入队，满了就丢，
// 归类（会读 IP 情报、可能查库）留给告警循环（processCloudPulls），不把锁等待和查库带进拉取。
func (s *Service) NotePulled(ctx context.Context, ip, token string) {
	if ip == "" || token == "" || reqmeta.From(ctx).Ops {
		return
	}
	c, ok := s.cloudPending.take(cloudPendingKey(ip, TokenHash(token)), s.clock())
	if !ok {
		return
	}
	if c.classified {
		s.tallyCloudPull(c.cl, ip)
		return
	}
	select {
	case s.cloudQ <- cloudPull{addr: c.addr, ip: ip}:
	default:
	}
}

// tallyCloudPull 认出阿里云 / 腾讯云 / 华为云就记下（同一天同一 IP 只记一次，见 listHitTally）。
func (s *Service) tallyCloudPull(cl ipintel.Class, ip string) {
	if v := cloudVendor(cl.ASName); v != "" {
		s.cloudPulls.note(listHit{ip: ip, scope: cl.ASName, vendor: v}, s.clock())
	}
}

// processCloudPulls 由告警循环调：取出入队的来源，同一 IP 这趟只归一次类，最多归 cloudPullBatch 个。
func (s *Service) processCloudPulls(ctx context.Context) {
	if s.class == nil {
		return
	}
	seen := map[string]bool{}
	for {
		var p cloudPull
		select {
		case p = <-s.cloudQ:
		default:
			return
		}
		if seen[p.ip] || len(seen) >= cloudPullBatch {
			continue
		}
		seen[p.ip] = true
		s.tallyCloudPull(s.class.ClassifySource(ctx, p.addr), p.ip)
	}
}

// sendCloudPulls 由 checkAlerts 调：先归类入队的来源，再把今天新出现的云厂商来源逐个告警。
func (s *Service) sendCloudPulls(ctx context.Context) {
	s.cloudPending.sweep(s.clock())
	s.processCloudPulls(ctx)
	day, hits, overflow := s.cloudPulls.take(s.clock())
	d := strconv.FormatInt(day, 10)
	for _, h := range hits {
		as := h.scope
		if as != "" {
			as = "，" + as
		}
		s.send(ctx, Alert{
			Key:      "guard-cloudpull:" + h.ip + ":" + d,
			Title:    h.vendor + "机房来源拉订阅，没命中任何规则",
			Server:   "订阅防御",
			Detail:   "来源 " + h.ip + "（" + h.vendor + as + "）拉到了订阅：不是聊天软件的链接预览，也不在拦截名单里。同一来源当天只提醒一次。",
			Advice:   "到「安全 › 溯源」用这个 IP 看是哪个账号、拉了几次；是测活或转卖就把来源加进「安全 › 名单」，是用户自己的云服务器就不用管。",
			Severity: AlertWarn,
			Trace:    "ip=" + h.ip,
		})
	}
	if overflow {
		s.send(ctx, Alert{
			Key:      "guard-cloudpull-many:" + d,
			Title:    "云厂商机房来源拉订阅很多",
			Server:   "订阅防御",
			Detail:   "今天从阿里云 / 腾讯云 / 华为云机房拉订阅、没命中规则的来源已超过 " + strconv.Itoa(listHitDayMax) + " 个，之后不再逐个告警",
			Advice:   "到「安全 › 日志 › 访问日志」按来源看明细，确认是不是有人批量测活。",
			Severity: AlertInfo,
		})
	}
}
