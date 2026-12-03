package db

import (
	"context"
	"slices"
	"testing"
)

// 回滚到保存点只丢掉保存点之后登记的提交后函数：之前的照留，被丢掉的去重键可以再登记。
func TestDropHooksSinceSavepoint(t *testing.T) {
	ctx := WithTxState(context.Background(), NewTxState(nil))
	var ran []string
	add := func(key, name string) { AddHook(ctx, key, func(context.Context) { ran = append(ran, name) }) }
	run := func(st *TxState) []string {
		ran = nil
		for _, h := range st.Hooks() {
			h(ctx)
		}
		return ran
	}
	st := stateFrom(ctx)

	add("a", "a")
	add("", "无键1")
	markHooks(ctx, "sp")
	add("b", "b")
	add("a", "a 重复") // 保存点之前已登记过 a：去重掉，回滚也不能把 a 删掉
	add("", "无键2")
	dropHooksSince(ctx, "sp")
	if got := run(st); !slices.Equal(got, []string{"a", "无键1"}) {
		t.Fatalf("回滚后剩 %v", got)
	}

	add("b", "b 再登记") // b 的键随回滚放开
	add("a", "a 仍去重")
	if got := run(st); !slices.Equal(got, []string{"a", "无键1", "b 再登记"}) {
		t.Fatalf("再登记后 %v", got)
	}

	// 同名保存点重开记新位置；没开过的保存点名不动任何东西
	markHooks(ctx, "sp")
	add("c", "c")
	dropHooksSince(ctx, "没开过")
	dropHooksSince(ctx, "sp")
	if got := run(st); !slices.Equal(got, []string{"a", "无键1", "b 再登记"}) {
		t.Fatalf("第二次回滚后 %v", got)
	}

	// 没有事务时两个函数都什么也不做
	markHooks(context.Background(), "sp")
	dropHooksSince(context.Background(), "sp")
}
