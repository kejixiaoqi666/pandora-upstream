package kernel

import (
	"errors"
	"net"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestNodeSpeedHandoffAfterFailedApply(t *testing.T) {
	for _, stage := range []string{"Build", "Start"} {
		t.Run(stage, func(t *testing.T) {
			p := lifecycleProto{name: "trojan", raw: map[string]any{"speed_limit_kbps": 800}}
			u := core.User{ID: 7, UUID: "speed-restore"}
			old, _, tag := startLifecycleCore(t, p, []core.User{u})
			before := old.inbounds[tag]
			first := before.adapter.(*trojanAdapter).limiters.For(u)
			cfg := before.spec.Config
			routing := &core.Routing{Final: "missing-outbound"}
			if stage == "Start" {
				busy, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer busy.Close()
				cfg.Port = busy.Addr().(*net.TCPAddr).Port
				cfg.Raw = map[string]any{"speed_limit_kbps": 1600}
				routing = nil
			}
			var applyErr *core.ConfigApplyError
			if err := old.ApplyInbound(&cfg, routing); !errors.As(err, &applyErr) || !applyErr.PreviousPreserved {
				t.Fatalf("候选失败应保留旧配置，得到 %v", err)
			}
			active := old.inbounds[tag]
			if active == nil || (active == before) != (stage == "Build") {
				t.Fatal("路由失败应保留原实例，启动失败应重建实例")
			}
			if stage == "Start" {
				if err := old.AddUsers(tag, []core.User{u}); err != nil {
					t.Fatal(err)
				}
				first = active.adapter.(*trojanAdapter).limiters.For(u)
			}
			if first == nil || int(first.Limit()) != core.SpeedLimitBytesPerSecond(800) {
				t.Fatal("活动入站未沿用旧配置的节点限速")
			}
			next, _, _ := startLifecycleCore(t, p, []core.User{u})
			users := map[string][]int64{"": {u.ID}}
			data := make([]byte, old.SpeedTableSize(users))
			for _, k := range []*NativeCore{old, next} {
				stop, err := k.BindSpeeds(users, nil, data, k == old)
				if err != nil {
					t.Fatal(err)
				}
				defer stop()
			}
			second := next.inbounds[tag].adapter.(*trojanAdapter).limiters.For(u)
			if !core.AllowSpeed(first, 90000, 0) || core.AllowSpeed(second, 90000, 0) {
				t.Fatal("活动入站与新代没有共用节点桶")
			}
		})
	}
}

func TestNodeSpeedHandoff(t *testing.T) {
	users := map[string][]int64{"": {7, 8}}
	speeds := map[string]map[int64]int{"": {8: 1200}}
	data := make([]byte, 8*6)
	setup := func() (*NativeCore, []*ss2022Adapter) {
		k := NewNativeCore(nil)
		var adapters []*ss2022Adapter
		for _, tag := range []string{"b", "a", "free"} {
			cfg := core.InboundConfig{Tag: tag}
			if tag != "free" {
				cfg.Raw = map[string]any{"speed_limit_kbps": 800}
			}
			a := &ss2022Adapter{}
			k.inbounds[tag] = &nativeInbound{spec: InboundSpec{Config: cfg}, adapter: a, speeds: k.shareLimiters(a, &cfg)}
			adapters = append(adapters, a)
		}
		return k, adapters
	}
	old, a := setup()
	next, b := setup()
	u := core.User{ID: 7}
	first := a[0].limiters.For(u)
	for _, k := range []*NativeCore{old, next} {
		stop, err := k.BindSpeeds(users, speeds, data, k == old)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
	}
	if !core.AllowSpeed(first, 90000, 0) || core.AllowSpeed(b[0].limiters.For(u), 90000, 0) {
		t.Fatal("同节点同用户跨代重复放行")
	}
	if !core.AllowSpeed(b[1].limiters.For(u), 90000, 0) {
		t.Fatal("同速不同节点误共用桶")
	}
	u = core.User{ID: 8, SpeedLimit: 1200}
	if !core.AllowSpeed(a[0].limiters.For(u), 90000, 0) || core.AllowSpeed(b[1].limiters.For(u), 90000, 0) || core.AllowSpeed(b[2].limiters.For(u), 90000, 0) {
		t.Fatal("跨节点或跨代绕过用户总限速")
	}
}

func TestConnQuotaHandoff(t *testing.T) {
	old, next := NewNativeCore(nil), NewNativeCore(nil)
	a, b := "0000000a/", "0000000b/"
	users := map[string][]int64{a: {7}, b: {7}}
	for _, k := range []*NativeCore{old, next} {
		for scope := range users {
			k.connQuotaFor(scope).setUsers([]core.User{{ID: 7, ConnLimit: 2}})
		}
	}
	mustOpen := func(k *NativeCore, scope string) func() {
		t.Helper()
		release, ok := k.connQuotaFor(scope).acquire(7)
		if !ok {
			t.Fatal("空余名额被拒")
		}
		return release
	}
	first := mustOpen(old, a)
	data := make([]byte, 16)
	undo, err := old.BindQuotas(users, data, true)
	if err != nil {
		t.Fatal(err)
	}
	defer undo()
	detach, err := next.BindQuotas(users, data, false)
	if err != nil {
		t.Fatal(err)
	}
	second := mustOpen(next, a)
	for _, k := range []*NativeCore{old, next} {
		if _, ok := k.connQuotaFor(a).acquire(7); ok {
			t.Fatal("两代超额放行")
		}
	}
	mustOpen(next, b)()
	first()
	first()
	third := mustOpen(next, a)
	next.connQuotaFor(a).setUsers([]core.User{{ID: 7, ConnLimit: 1}})
	third()
	if _, ok := old.connQuotaFor(a).acquire(7); ok {
		t.Fatal("旧代没有遵守收紧后的上限")
	}
	detach()
	second()
	mustOpen(next, a)()
}
