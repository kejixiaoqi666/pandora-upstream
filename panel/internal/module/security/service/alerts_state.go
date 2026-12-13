package service

import "net/netip"

// alertTallies 是告警用的来源计数，内嵌进 Service（字段名照旧是 s.scans 等）。
type alertTallies struct {
	// scans 是今天在猜订阅链接的来源（告警用，alerts.go），零值可用
	scans scanTally
	// listHits 是新命中拦截名单的来源（告警用，alerts_listhit.go），同一来源 30 天告一次（New 里设 quiet）
	listHits listHitTally
	// cloudPulls 是今天从阿里云 / 腾讯云 / 华为云机房拉订阅、没命中规则的来源（告警用，alerts_cloud.go），零值可用
	cloudPulls listHitTally
	// cloudQ 是还没归类的放行来源（alerts_cloud.go）：订阅热路径只非阻塞入队，满了就丢；告警循环里再归类、计数。
	// nil（没经 New 构造）时入队一律走丢弃分支
	cloudQ chan cloudPull
	// cloudPending 是判定放行、等订阅入口确认下发的机房来源候选（alerts_cloud.go），零值可用
	cloudPending cloudPendingSet
}

// cloudPull 是一次已下发订阅的拉取的来源，等后台归类。
type cloudPull struct {
	addr netip.Addr
	ip   string
}
