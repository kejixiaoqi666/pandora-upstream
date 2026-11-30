package core

import "github.com/aegispanel/nodeagent/access"

// 访问留证的上报视图（docs/pdnd-access-log.md）。留证文件按面板分目录，每个面板各有一条游标。

// AccessSource 由带留证记录器的内核实现：按面板名取待交付窗口、确认交付。
type AccessSource interface {
	AccessPending(panel string, maxBuckets int) (access.Pending, error)
	AccessAck(panel string, c access.Cursor) error
	AccessStats() access.Stats
}

// AccessReporter 是 node.Server 看到的视图：已经绑定到自己的面板（单面板用 access.DefaultPanel，
// 多面板由 ScopedCore 按自己的 tag 前缀绑定）。
type AccessReporter interface {
	PendingAccess(maxBuckets int) (access.Pending, error)
	AckAccess(c access.Cursor) error
	AccessStats() access.Stats
}

var _ AccessReporter = (*ScopedCore)(nil)

// panelName 是这个面板在留证目录里的名字：tag 前缀去掉结尾的斜杠。
func (s *ScopedCore) panelName() string { return s.prefix[:len(s.prefix)-1] }

func (s *ScopedCore) PendingAccess(maxBuckets int) (access.Pending, error) {
	src, ok := s.inner.(AccessSource)
	if !ok {
		return access.Pending{}, nil
	}
	return src.AccessPending(s.panelName(), maxBuckets)
}

func (s *ScopedCore) AckAccess(c access.Cursor) error {
	src, ok := s.inner.(AccessSource)
	if !ok {
		return nil
	}
	return src.AccessAck(s.panelName(), c)
}

func (s *ScopedCore) AccessStats() access.Stats {
	if src, ok := s.inner.(AccessSource); ok {
		return src.AccessStats()
	}
	return access.Stats{}
}
