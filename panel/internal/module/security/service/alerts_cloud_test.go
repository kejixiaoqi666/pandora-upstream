package service

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func cloudSvc() (*Service, *fakeAlerter, *time.Time) {
	s := New(nil, nil, nil)
	al := &fakeAlerter{}
	s.UseAlerter(al)
	s.UseIPClass(byAddr{
		"203.0.113.10":  {Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASN: 37963, ASName: "ALIBABA-CN-NET - Hangzhou Alibaba Advertising Co.,Ltd.", Country: "CN"},
		"203.0.113.20":  {Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASN: 45090, ASName: "TENCENT-NET-AP Shenzhen Tencent Computer Systems Company Limited", Country: "CN"},
		"203.0.113.30":  {Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASN: 55990, ASName: "HWCSNET - Huawei Cloud Service data center", Country: "CN"},
		"198.51.100.40": {Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASN: 16509, ASName: "AMAZON-02 - Amazon.com, Inc.", Country: "US"},
		"198.51.100.50": {Kind: ipintel.KindISP, ASN: 4134, ASName: "CHINANET-BACKBONE - No.31,Jin-rong Street", Country: "CN", Domestic: true},
	})
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce}, []model.Rule{rule(KindIP, ActionDeny, ScopeAll, "203.0.113.30")}))
	return s, al, &now
}

func drainEvents(s *Service) []model.Event {
	var out []model.Event
	for len(s.events) > 0 {
		out = append(out, <-s.events)
	}
	return out
}

// 阿里云 / 腾讯云 / 华为云机房拉到订阅、没命中规则：告警一次（同一天同一 IP 不重复），写明厂商与溯源链接。
func TestCloudPullAlertsWhenNoRuleHits(t *testing.T) {
	ctx := context.Background()
	s, al, now := cloudSvc()
	for i := 0; i < 3; i++ {
		if got := deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa"); got != DecisionPass {
			t.Fatalf("没命中规则应放行，得到 %s", got)
		}
	}
	// 脚本 UA 也算没命中拦截规则（只记观察），照样提醒
	deliverCloudPull(s, ctx, "203.0.113.20", "curl/8.5.0", "tok-bbbbbbbbbbbb")
	s.checkAlerts(ctx)
	if len(al.got) != 2 {
		t.Fatalf("应各告一次共 2 条，得到 %d：%+v", len(al.got), al.got)
	}
	if a := al.got[0]; !strings.Contains(a.Title, "阿里云") || !strings.Contains(a.Detail, "203.0.113.10") || a.Trace != "ip=203.0.113.10" {
		t.Fatalf("阿里云告警内容不对：%+v", a)
	}
	if !strings.Contains(al.got[1].Title, "腾讯云") {
		t.Fatalf("应认出腾讯云：%+v", al.got[1])
	}
	deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
	s.checkAlerts(ctx)
	if len(al.got) != 2 {
		t.Fatal("同一天同一 IP 不应再告")
	}
	*now = now.Add(24 * time.Hour)
	deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
	s.checkAlerts(ctx)
	if len(al.got) != 3 {
		t.Fatalf("次日再出现应再告，得到 %d", len(al.got))
	}
}

// 聊天软件的链接预览：照拦、记下是哪家软件，不发云厂商告警；拦截名单里的、别家机房、家宽、网站入口、不带令牌的都不发。
func TestCloudPullSkipsPreviewListedAndOthers(t *testing.T) {
	ctx := context.Background()
	s, al, _ := cloudSvc()
	wechat := "Mozilla/5.0 (Linux; Android 16; 24117RK2CC) AppleWebKit/537.36 MicroMessenger/8.0.50"
	if got := deliverCloudPull(s, ctx, "203.0.113.20", wechat, "tok-aaaaaaaaaaaa"); got != DecisionBlock {
		t.Fatalf("微信预览应拦，得到 %s", got)
	}
	if got := deliverCloudPull(s, ctx, "203.0.113.10", "Mozilla/5.0 QQ/9.0.0", "tok-aaaaaaaaaaaa"); got != DecisionBlock {
		t.Fatalf("QQ 预览应拦，得到 %s", got)
	}
	evs := drainEvents(s)
	if len(evs) != 2 || evs[0].Reason != ReasonLinkPreview || evs[0].Detail != "微信" || evs[1].Detail != "QQ" {
		t.Fatalf("预览拦截应记下软件名：%+v", evs)
	}
	deliverCloudPull(s, ctx, "203.0.113.30", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")  // 名单里的
	deliverCloudPull(s, ctx, "198.51.100.40", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa") // 别家机房
	deliverCloudPull(s, ctx, "198.51.100.50", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa") // 家宽
	s.Check(ctx, ScopeSite, "203.0.113.10", "Mozilla/5.0", "")                          // 网站入口
	deliverCloudPull(s, ctx, "203.0.113.20", "clash-verge/v2.0.0", "")                  // 不带令牌
	s.Check(ctx, ScopeSubscription, "203.0.113.20", "", "tok-aaaaaaaaaaaa")             // 私有 DoH
	s.checkAlerts(ctx)
	for _, a := range al.got {
		if strings.Contains(a.Title, "机房来源") {
			t.Fatalf("不该发云厂商告警：%+v", a)
		}
	}
}

// 自家机器开在这三家云上时，挂着自家节点更新订阅的用户来源就是它：不告警；同网段的其他地址照告。
func TestCloudPullSkipsOwnMachines(t *testing.T) {
	ctx := context.Background()
	s, al, _ := cloudSvc()
	snap := s.snap.Load()
	// 宽的网段标记不算「确定是自家机器」，只有 ownExact 里的精确地址不告警
	snap.ownIPs.add("203.0.113.0/24")
	snap.ownIPs.seal()
	snap.ownExact.add("203.0.113.20")
	snap.ownExact.seal()
	if got := deliverCloudPull(s, ctx, "203.0.113.20", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa"); got != DecisionPass {
		t.Fatalf("自家出口应放行，得到 %s", got)
	}
	deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-bbbbbbbbbbbb")
	s.checkAlerts(ctx)
	if len(al.got) != 1 || !strings.Contains(al.got[0].Title, "阿里云") {
		t.Fatalf("只该告阿里云那一条，自家机器不告：%+v", al.got)
	}
}

func deliverCloudPull(s *Service, ctx context.Context, ip, ua, token string) string {
	decision, delivered := s.CheckPull(ctx, ip, ua, token)
	if decision == DecisionPass && delivered != nil {
		delivered()
	}
	return decision
}

func TestCloudPullNeedsSameRequestDelivery(t *testing.T) {
	ctx := context.Background()
	s, al, _ := cloudSvc()
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor}, []model.Rule{rule(KindUA, ActionDeny, ScopeAll, "badtool")}))
	// 只打开导入页，随后同一链接命中监控规则。两次都不符合告警条件。
	s.CheckPull(ctx, "203.0.113.10", "Mozilla/5.0", "tok-aaaaaaaaaaaa")
	if got := deliverCloudPull(s, ctx, "203.0.113.10", "badtool/1.0", "tok-aaaaaaaaaaaa"); got != DecisionPass {
		t.Fatalf("监控模式应放行，得到 %s", got)
	}
	s.checkAlerts(ctx)
	for _, a := range al.got {
		if strings.Contains(a.Title, "机房来源") {
			t.Fatalf("未下发与监控命中不应触发：%s", a.Title)
		}
	}
}

func TestUndeliveredPullsDoNotCrowdOutCloudAlert(t *testing.T) {
	ctx := context.Background()
	s, al, _ := cloudSvc()
	for i := range 5000 {
		s.CheckPull(ctx, "198.51.100.50", "clash-verge/v2.0.0", "tok-undelivered-"+strconv.Itoa(i))
	}
	deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
	s.checkAlerts(ctx)
	if len(al.got) != 1 || !strings.Contains(al.got[0].Title, "阿里云") {
		t.Fatalf("未下发的请求不应挤掉真实拉取：%+v", al.got)
	}
}

func TestCloudVendor(t *testing.T) {
	for as, want := range map[string]string{
		"ALIBABA-CN-NET - Hangzhou Alibaba Advertising Co.,Ltd.": "阿里云",
		"Alibaba (US) Technology Co., Ltd.":                      "阿里云",
		"TENCENT-NET-AP Shenzhen Tencent Computer Systems":       "腾讯云",
		"HWCSNET - Huawei Cloud Service data center":             "华为云",
		"AMAZON-02 - Amazon.com, Inc.":                           "",
		"CHINANET-BACKBONE":                                      "",
		"":                                                       "",
	} {
		if got := cloudVendor(as); got != want {
			t.Fatalf("%q 应认成 %q，得到 %q", as, want, got)
		}
	}
}

// blockingClass 归类时卡住，直到 release 关闭（模拟 IP 情报锁等待或查库慢）。
type blockingClass struct {
	byAddr
	release chan struct{}
}

func (b blockingClass) ClassifySource(ctx context.Context, a netip.Addr) ipintel.Class {
	<-b.release
	return b.byAddr.ClassifySource(ctx, a)
}

// 归类慢不能拖住订阅拉取：放行路径只入队，归类和计数在告警循环里做。
func TestCloudPullDoesNotBlockOnClassifier(t *testing.T) {
	ctx := context.Background()
	s, al, _ := cloudSvc()
	bc := blockingClass{byAddr: s.class.(byAddr), release: make(chan struct{})}
	s.UseIPClass(bc)
	done := make(chan string, 1)
	go func() { done <- deliverCloudPull(s, ctx, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa") }()
	select {
	case got := <-done:
		if got != DecisionPass {
			t.Fatalf("没命中规则应放行，得到 %s", got)
		}
	case <-time.After(2 * time.Second):
		close(bc.release)
		t.Fatal("归类卡住时 CheckPull 不该跟着卡住")
	}
	close(bc.release)
	s.checkAlerts(ctx)
	if len(al.got) != 1 || !strings.Contains(al.got[0].Title, "阿里云") {
		t.Fatalf("告警循环里归类后应告一次阿里云：%+v", al.got)
	}
}

// 队列满了就丢，不阻塞（宁可少告）。
func TestCloudPullQueueDropsWhenFull(t *testing.T) {
	s, _, _ := cloudSvc()
	for i := 0; i < cloudPullQueue; i++ {
		s.cloudQ <- cloudPull{}
	}
	done := make(chan struct{})
	go func() {
		deliverCloudPull(s, context.Background(), "203.0.113.20", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("队列满时入队应直接丢弃")
	}
}
