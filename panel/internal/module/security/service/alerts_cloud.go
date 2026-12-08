package service

import (
	"context"
	"strconv"
	"strings"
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

// noteCloudPull 在热路径里登记一次「云厂商来源拉订阅、没命中规则」；分类只在这里按需算一次（lazyClass 有缓存）。
func (s *Service) noteCloudPull(ctx context.Context, lc *lazyClass, ip string) {
	if s.class == nil || s.alerter == nil || !lc.addr.IsValid() {
		return
	}
	cl := lc.get(ctx)
	v := cloudVendor(cl.ASName)
	if v == "" {
		return
	}
	s.cloudPulls.note(listHit{ip: ip, scope: cl.ASName, vendor: v}, s.clock())
}

// sendCloudPulls 由 checkAlerts 调：把今天新出现的云厂商来源逐个告警。
func (s *Service) sendCloudPulls(ctx context.Context) {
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
