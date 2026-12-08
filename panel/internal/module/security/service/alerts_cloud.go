package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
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

// noteCloudPull 在订阅热路径里登记一次「放行了、没命中规则」的来源。
// 这次判定已经归过类（开了机房 / 扫描器拦截或风险评分）就直接用，不多花；没归过类只非阻塞入队，满了就丢，
// 归类（会读 IP 情报、可能查库）留给告警循环（processCloudPulls），不把锁等待和查库带进拉取。
func (s *Service) noteCloudPull(lc *lazyClass, ip string) {
	if s.class == nil || s.alerter == nil || !lc.addr.IsValid() {
		return
	}
	if lc.done {
		s.tallyCloudPull(lc.cl, ip)
		return
	}
	select {
	case s.cloudQ <- cloudPull{addr: lc.addr, ip: ip}:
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
