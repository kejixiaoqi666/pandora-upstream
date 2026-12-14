package kernel

import (
	"github.com/aegispanel/nodeagent/core"
	"testing"
)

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
