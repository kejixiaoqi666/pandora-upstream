package service

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 云厂商来源告警：阿里云 / 腾讯云 / 华为云机房的地址拉订阅、却没命中任何规则（不是聊天软件的链接预览、不在名单里、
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
const (
	cloudPullQueue = 1024
	cloudPullBatch = 256
)

// cloudNetwork 只定义汇总里的「同段」，不参与自家地址判定。
func cloudNetwork(a netip.Addr) netip.Prefix {
	a = a.Unmap()
	if a.Is4() {
		return netip.PrefixFrom(a, 24).Masked()
	}
	return netip.PrefixFrom(a, 64).Masked()
}

// noteCloudPull 在订阅热路径里登记一次「放行了、没命中规则」的来源。
// 这次判定已经归过类（开了机房 / 扫描器拦截或风险评分）就直接用，不多花；没归过类只非阻塞入队，满了就丢，
// 归类（会读 IP 情报、可能查库）留给告警循环（processCloudPulls），不把锁等待和查库带进拉取。
func (s *Service) noteCloudPull(snap *snapshot, lc *lazyClass, ip string) {
	if s.class == nil || s.alerter == nil || !lc.addr.IsValid() {
		return
	}
	// 用户挂着自家节点更新订阅，精确地址一律不告、不占队列。只数能确认属于这三家的跳过，查不到另计。
	if snap.ownExact.hasAddr(lc.addr) {
		info, _ := s.cloudStats.intel.Load().Lookup(lc.addr)
		if info.Name == "" {
			s.cloudStats.ownUnknown.Add(1)
		} else if cloudVendor(info.Name) != "" {
			s.cloudStats.ownCloudSkipped.Add(1)
		}
		return
	}
	if snap.ownNets == nil {
		s.cloudStats.ownUnavailable.Add(1)
	}
	p := cloudPull{addr: lc.addr, ip: ip, nearOwn: snap.ownNets[cloudNetwork(lc.addr)]}
	if lc.done {
		s.tallyCloudPull(lc.cl, p)
		return
	}
	select {
	case s.cloudQ <- p:
	default:
		s.cloudStats.dropped.Add(1)
	}
}

// tallyCloudPull 认出阿里云 / 腾讯云 / 华为云就记下（同一天同一 IP 只记一次，见 listHitTally）。
func (s *Service) tallyCloudPull(cl ipintel.Class, p cloudPull) {
	if v := cloudVendor(cl.ASName); v != "" {
		if p.nearOwn {
			s.cloudStats.nearCloud.Add(1)
		}
		s.cloudPulls.note(listHit{ip: p.ip, scope: cl.ASName, vendor: v, nearOwn: p.nearOwn}, s.clock())
	} else if p.nearOwn && cl.ASName == "" {
		s.cloudStats.nearUnknown.Add(1)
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
		if seen[p.ip] {
			continue
		}
		if len(seen) >= cloudPullBatch {
			s.cloudStats.dropped.Add(1)
			continue
		}
		seen[p.ip] = true
		s.tallyCloudPull(s.class.ClassifySource(ctx, p.addr), p)
	}
}

// sendCloudPulls 由 checkAlerts 调：先归类入队的来源，再把今天新出现的云厂商来源逐个告警。
func (s *Service) sendCloudPulls(ctx context.Context) {
	s.processCloudPulls(ctx)
	day, hits, overflow := s.cloudPulls.take(s.clock())
	d := strconv.FormatInt(day, 10)
	for _, h := range hits {
		as := h.scope
		if as != "" {
			as = "，" + as
		}
		if s.send(ctx, Alert{
			Key:      "guard-cloudpull:" + h.ip + ":" + d,
			Title:    h.vendor + "机房来源拉订阅，没命中任何规则",
			Server:   "订阅防御",
			Detail:   "来源 " + h.ip + "（" + h.vendor + as + "）拉到了订阅：不是聊天软件的链接预览，也不在拦截名单里。同一来源当天只提醒一次。",
			Advice:   "到「安全 › 溯源」用这个 IP 看是哪个账号、拉了几次；是测活或转卖就把来源加进「安全 › 名单」，是用户自己的云服务器就不用管。",
			Severity: AlertWarn,
			Trace:    "ip=" + h.ip,
		}) {
			s.cloudStats.recorded++
			if h.nearOwn {
				s.cloudStats.nearRecorded++
			}
		} else {
			s.cloudStats.failed++
		}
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
	s.logCloudPulls(ctx)
}

// 每分钟记一次增量，零次也记。near_cloud 是同段来源被认成目标厂商的次数（排队的每批每 IP 一次），
// recorded 只数逐条写进告警中心的次数，不含超限汇总，也不代表群消息送达。
func (s *Service) logCloudPulls(ctx context.Context) {
	c := &s.cloudStats
	now := s.clock().Truncate(time.Minute)
	if now.Equal(c.lastLog) {
		return
	}
	plog.From(ctx).Info("云来源告警汇总",
		zap.Int64("own_cloud_skipped", c.ownCloudSkipped.Swap(0)), zap.Int64("own_unknown", c.ownUnknown.Swap(0)),
		zap.Int64("near_cloud", c.nearCloud.Swap(0)), zap.Int64("near_unknown", c.nearUnknown.Swap(0)),
		zap.Int("near_recorded", c.nearRecorded), zap.Int("recorded", c.recorded), zap.Int("failed", c.failed),
		zap.Int64("dropped", c.dropped.Swap(0)), zap.Int64("own_unavailable", c.ownUnavailable.Swap(0)))
	c.lastLog, c.recorded, c.nearRecorded, c.failed = now, 0, 0, 0
	// 取表可能查库，只在后台做，不能拖慢防御名单的首次载入。首轮取表前的自家请求算归属未知。
	if s.nodes != nil {
		table, _ := s.nodes.DefenseIntelTable(ctx)
		c.intel.Store(table)
	}
}
