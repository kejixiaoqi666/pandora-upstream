package kernel

import (
	"errors"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestApplyInboundWithUsersDuringDrain(t *testing.T) {
	c := newTestNativeCore(t)
	cfg := core.InboundConfig{
		Tag: deviceTag, Protocol: "vless", Listen: "127.0.0.1", Port: reservePort(t),
		Raw: map[string]any{"network": "tcp", "security": "none", "bandwidth_limit_mbps": float64(1)},
	}
	u := core.User{ID: 7, UUID: "11111111-2222-4333-8444-555555555555", DeviceLimit: 1}
	apply := func() error { return c.ApplyInboundWithUsers(&cfg, nil, []core.User{u}) }
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	serving := c.inbounds[deviceTag]
	old, tracker := deviceCore()
	if !tracker.enter(u, "192.0.2.1") {
		t.Fatal("旧代未占住设备名额")
	}
	f := deviceFile(t)
	limits := map[string]map[int64]int{deviceTag: {u.ID: 1}}
	bindTestDevices(t, old, f, limits, true)
	detach := bindTestDevices(t, c, f, limits, false)
	unbind := BindBandwidth(c.BandwidthBuckets(), make([]byte, 8), true)
	// 模拟旧代已经用完共享带宽，避免依赖发包时序。
	serving.plane.bw.shared.Store(time.Now().Add(time.Minute).UnixNano())
	c.AttachDrain(func(string, []string, bool) {})
	checkLimits := func() {
		t.Helper()
		in := c.inbounds[deviceTag]
		if in.adapter.(*vlessAdapter).online.enter(u, "192.0.2.2") {
			t.Error("旧代已占满设备名额，新代仍放行另一 IP")
		}
		if in.plane.bw.allowPacket(100) {
			t.Error("共享带宽已耗尽，新代仍放行数据包")
		}
	}
	checkLimits()
	if err := c.SetRouting(deviceTag, &core.Routing{}); err != nil {
		t.Fatal(err)
	}
	port := cfg.Port
	cfg.Port = reservePort(t)
	err := apply()
	checkLimits()
	var rejected *core.ConfigApplyError
	if !errors.As(err, &rejected) || !rejected.PreviousPreserved || c.inbounds[deviceTag] != serving {
		t.Fatalf("排空时未保留原入站：%v", err)
	}
	assertPortServing(t, "tcp", port)
	detach()
	unbind()
	c.AttachDrain(nil)
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	assertPortServing(t, "tcp", cfg.Port)
}

func TestDrainAllowsNewTagAndDelete(t *testing.T) {
	c := newTestNativeCore(t)
	var stopped string
	c.AttachDrain(func(tag string, _ []string, stop bool) {
		if stop {
			stopped = tag
		}
	})
	cfg := &core.InboundConfig{Tag: "new", Protocol: "vless", Listen: "127.0.0.1", Port: reservePort(t)}
	if err := c.ApplyInboundWithUsers(cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.DelInbound(cfg.Tag); err != nil || stopped != cfg.Tag {
		t.Fatalf("排空期间删除未通知旧代：tag=%q err=%v", stopped, err)
	}
}
