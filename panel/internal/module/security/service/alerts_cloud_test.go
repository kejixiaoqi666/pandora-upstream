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

// pullOK 模拟一次完整的订阅拉取：防御中心判定放行后，订阅入口真下发了订阅（NotePulled）。
func pullOK(s *Service, ip, ua, tok string) string {
	ctx := context.Background()
	got := s.CheckPull(ctx, ip, ua, tok)
	if got == DecisionPass {
		s.NotePulled(ctx, ip, tok)
	}
	return got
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
		if got := pullOK(s, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa"); got != DecisionPass {
			t.Fatalf("没命中规则应放行，得到 %s", got)
		}
	}
	// 脚本 UA 也算没命中拦截规则（只记观察），照样提醒
	pullOK(s, "203.0.113.20", "curl/8.5.0", "tok-bbbbbbbbbbbb")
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
	pullOK(s, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
	s.checkAlerts(ctx)
	if len(al.got) != 2 {
		t.Fatal("同一天同一 IP 不应再告")
	}
	*now = now.Add(24 * time.Hour)
	pullOK(s, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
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
	if got := s.CheckPull(ctx, "203.0.113.20", wechat, "tok-aaaaaaaaaaaa"); got != DecisionBlock {
		t.Fatalf("微信预览应拦，得到 %s", got)
	}
	if got := s.CheckPull(ctx, "203.0.113.10", "Mozilla/5.0 QQ/9.0.0", "tok-aaaaaaaaaaaa"); got != DecisionBlock {
		t.Fatalf("QQ 预览应拦，得到 %s", got)
	}
	evs := drainEvents(s)
	if len(evs) != 2 || evs[0].Reason != ReasonLinkPreview || evs[0].Detail != "微信" || evs[1].Detail != "QQ" {
		t.Fatalf("预览拦截应记下软件名：%+v", evs)
	}
	pullOK(s, "203.0.113.30", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")     // 名单里的
	pullOK(s, "198.51.100.40", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")    // 别家机房
	pullOK(s, "198.51.100.50", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")    // 家宽
	s.Check(ctx, ScopeSite, "203.0.113.10", "Mozilla/5.0", "")              // 网站入口
	pullOK(s, "203.0.113.20", "clash-verge/v2.0.0", "")                     // 不带令牌
	s.Check(ctx, ScopeSubscription, "203.0.113.20", "", "tok-aaaaaaaaaaaa") // 私有 DoH
	s.checkAlerts(ctx)
	for _, a := range al.got {
		if strings.Contains(a.Title, "机房来源") {
			t.Fatalf("不该发云厂商告警：%+v", a)
		}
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
	go func() { done <- pullOK(s, "203.0.113.10", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa") }()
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
		pullOK(s, "203.0.113.20", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("队列满时入队应直接丢弃")
	}
}

// 判定放行但订阅入口没报下发（令牌无效、爬虫撞上两段路径）：不告；令牌对不上、候选过期也不告。
func TestCloudPullNeedsDelivery(t *testing.T) {
	ctx := context.Background()
	s, al, now := cloudSvc()
	// 只判定、没下发（订阅入口回伪装 404）
	s.CheckPull(ctx, "203.0.113.10", "Mozilla/5.0 Chrome/101.0.4951.67", "tok-notexist0000")
	// 下发的是别的令牌：对不上候选
	s.CheckPull(ctx, "203.0.113.20", "clash-verge/v2.0.0", "tok-aaaaaaaaaaaa")
	s.NotePulled(ctx, "203.0.113.20", "tok-bbbbbbbbbbbb")
	// 判定后过了很久才报下发：候选已作废
	s.CheckPull(ctx, "203.0.113.20", "clash-verge/v2.0.0", "tok-cccccccccccc")
	*now = now.Add(2 * cloudPendingTTL)
	s.NotePulled(ctx, "203.0.113.20", "tok-cccccccccccc")
	// 没经判定直接报下发（被名单放行的不记候选）也不告
	s.NotePulled(ctx, "203.0.113.10", "tok-dddddddddddd")
	s.checkAlerts(ctx)
	for _, a := range al.got {
		if strings.Contains(a.Title, "机房来源") {
			t.Fatalf("没真下发不该发云厂商告警：%+v", a)
		}
	}
	if n := len(s.cloudPending.m); n != 0 {
		t.Fatalf("过期候选应在告警循环里清掉，还剩 %d", n)
	}
}

// 候选满了新的直接丢，不阻塞也不涨内存（宁可少告）。
func TestCloudPendingCapped(t *testing.T) {
	var p cloudPendingSet
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < cloudPendingMax+10; i++ {
		p.put(cloudPendingKey("203.0.113.10", strconv.Itoa(i)), cloudCand{at: at})
	}
	if len(p.m) != cloudPendingMax {
		t.Fatalf("候选应封顶 %d，得到 %d", cloudPendingMax, len(p.m))
	}
	// 过期的会在满时腾出位置
	p.put("new", cloudCand{at: at.Add(2 * cloudPendingTTL)})
	if _, ok := p.m["new"]; !ok || len(p.m) != 1 {
		t.Fatalf("满时应先清过期再放入，得到 %d 条", len(p.m))
	}
}
