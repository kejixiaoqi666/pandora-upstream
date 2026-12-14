package kernel

import (
	"slices"

	"github.com/aegispanel/nodeagent/core"
)

func (c *NativeCore) HasNodeSpeedCap() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, in := range c.inbounds {
		if nodeSpeedCapKbps(&in.spec.Config) > 0 {
			return true
		}
	}
	return false
}

func (c *NativeCore) AttachDrain(f func(string, []string, bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drainChange = f
	c.drainOnline = nil
}
func (c *NativeCore) Draining() bool { c.mu.RLock(); defer c.mu.RUnlock(); return c.drainChange != nil }
func (c *NativeCore) notifyDrain(tag string, ids []string, stop bool) {
	c.mu.RLock()
	f := c.drainChange
	c.mu.RUnlock()
	if f != nil {
		f(tag, ids, stop)
	}
}
func (c *NativeCore) mergeOnline(tag string, online map[int64][]string) map[int64][]string {
	c.mu.RLock()
	old := c.drainOnline[tag]
	c.mu.RUnlock()
	for id, ips := range old {
		if online == nil {
			online = make(map[int64][]string)
		}
		for _, ip := range ips {
			if !slices.Contains(online[id], ip) {
				online[id] = append(online[id], ip)
			}
		}
	}
	return online
}

// DrainSnapshot 仅旧代调用，交出的增量由新代沿用原有报告确认机制。
func (c *NativeCore) DrainSnapshot() (map[string][]core.UserTraffic, map[string]map[int64][]string) {
	c.mu.RLock()
	tags := make([]string, 0, len(c.inbounds))
	for tag := range c.inbounds {
		tags = append(tags, tag)
	}
	c.mu.RUnlock()
	traffic := make(map[string][]core.UserTraffic)
	online := make(map[string]map[int64][]string)
	for _, tag := range tags {
		traffic[tag], _ = c.GetTraffic(tag)
		online[tag] = c.OnlineIPs(tag)
	}
	return traffic, online
}
func (c *NativeCore) MergeDrain(traffic map[string][]core.UserTraffic, online map[string]map[int64][]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drainOnline = online
	for tag, ts := range traffic {
		c.retiredTraffic[tag] = append(c.retiredTraffic[tag], ts...)
	}
}
