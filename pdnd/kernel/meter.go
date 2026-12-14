package kernel

import "github.com/aegispanel/nodeagent/internal/meter"

func (c *NativeCore) SetMeter(scope, dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.meters == nil {
		c.meters = make(map[string]*meter.Writer)
	}
	c.meters[scope] = meter.New(dir)
}
func (c *NativeCore) bindMeter(a Adapter, tag string) {
	if v, ok := a.(sessionTracker); ok {
		scope := tagScope(tag)
		s := v.userSessionTable()
		c.mu.RLock()
		s.meter = c.meters[scope]
		c.mu.RUnlock()
		s.nodeID = tag[len(scope):]
	}
}
