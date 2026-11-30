package service

// 扫描关联的来源：防御小时汇总里近期出现过扫描类场景的来源。usage 拿它现算设备键摘要，去在线历史里反查哪些订阅用过
// （行为规则的「扫描关联」，见 usage 的 RuleFacts）。

import (
	"context"
	"strings"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

const (
	// 至少这么多条事件才算「被扫描类信号标过」；一轮最多取这么多个来源。
	scannerLinkMinEvents = 3
	scannerLinkMaxRows   = 2000
)

// scannerScenarios 是算作「扫描类」的场景编号：多端口探测（9）、内核层端口扫描（11）、ClientHello 命中扫描工具指纹（12）。
// 其余场景（握手失败、认证失败等）真用户的网络抖动也会触发，不用来关联账号。
var scannerScenarios = []int16{9, 11, 12}

// ScannerSources 取近 usagesvc.ScannerLinkDays 天出现过扫描类场景、累计事件不少于 scannerLinkMinEvents 的来源（一条 SQL），
// 事件多的在前，最多 scannerLinkMaxRows 个。不排除认证成功过的来源：「既扫节点又用节点」正是要找的线索。
func (s *Service) ScannerSources(ctx context.Context) ([]usagesvc.ScannerSource, error) {
	rows, err := s.repo.ScannerSources(ctx, s.clock().AddDate(0, 0, -usagesvc.ScannerLinkDays), scannerScenarios, scannerLinkMinEvents, scannerLinkMaxRows)
	if err != nil {
		return nil, err
	}
	out := make([]usagesvc.ScannerSource, len(rows))
	for i, r := range rows {
		out[i] = usagesvc.ScannerSource{Source: r.Source, Events: r.Events, Scenarios: parseScenarios(r.Scenarios), LastSeen: r.LastSeen}
	}
	return out, nil
}

func parseScenarios(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				n = -1
				break
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			out = append(out, n)
		}
	}
	return out
}
