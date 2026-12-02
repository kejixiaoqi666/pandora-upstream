package kernel

import (
	"github.com/aegispanel/nodeagent/access"
	"github.com/aegispanel/nodeagent/core"
)

// 留证上报的内核端：把记录器的待交付窗口、确认和健康数交给 node 层。记录器为 nil（缺省）时都是空操作。

var (
	_ core.AccessSource   = (*NativeCore)(nil)
	_ core.AccessReporter = (*NativeCore)(nil)
)

// AccessPending 实现 core.AccessSource。
func (c *NativeCore) AccessPending(panel string, maxBuckets int) (access.Pending, error) {
	if c.access == nil {
		return access.Pending{}, nil
	}
	return c.access.Pending(panel, maxBuckets)
}

// AccessAck 实现 core.AccessSource。
func (c *NativeCore) AccessAck(panel string, cur access.Cursor) error {
	if c.access == nil {
		return nil
	}
	return c.access.Ack(panel, cur)
}

// AccessStats 实现 core.AccessSource 与 core.AccessReporter。
func (c *NativeCore) AccessStats() access.Stats {
	if c.access == nil {
		return access.Stats{}
	}
	return c.access.Stats()
}

// PendingAccess 实现 core.AccessReporter：单面板部署的内核没有 tag 前缀，留证在 default 目录。
func (c *NativeCore) PendingAccess(maxBuckets int) (access.Pending, error) {
	return c.AccessPending(access.DefaultPanel, maxBuckets)
}

// AckAccess 实现 core.AccessReporter。
func (c *NativeCore) AckAccess(cur access.Cursor) error {
	return c.AccessAck(access.DefaultPanel, cur)
}
