package kernel

import (
	"github.com/aegispanel/nodeagent/core"
	"testing"
)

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
			k.shareLimiters(a, &cfg)
			k.inbounds[tag] = &nativeInbound{spec: InboundSpec{Config: cfg}, adapter: a}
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
