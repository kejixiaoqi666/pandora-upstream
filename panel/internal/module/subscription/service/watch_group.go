package service

import (
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// 观察组（security 模块持有分组与诱饵，迁移 00213）：组内订阅拉订阅与私有 DoH 时，在 deliverableNodes 这一个咽喉
// 把命中的真地址换成本组的诱饵地址（render.WithHostBait）。按订阅分组，不换代理 UUID；内鬼组账号不吃诱饵（内鬼组优先）。

// WatchGroups 由 security 模块实现：订阅所在观察组给这个真地址配的诱饵（进程内快照，不查库）；开关关着时一律没有。
type WatchGroups interface {
	WatchBait(subscriptionID uuid.UUID, host string) (string, int, bool)
}

// UseWatchGroups 只在启动装配时调用（不并发安全）。
func (s *Service) UseWatchGroups(g WatchGroups) { s.watch = g }

// withWatchBait 给观察组里的订阅换上诱饵地址；没注入端口原样返回。
func (s *Service) withWatchBait(subID uuid.UUID, nodes []render.Node) []render.Node {
	if s.watch == nil {
		return nodes
	}
	return render.WithHostBait(nodes, func(host string) (string, int, bool) { return s.watch.WatchBait(subID, host) })
}
