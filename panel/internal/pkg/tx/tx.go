// Package tx 是 service 开事务的唯一入口。service 只依赖本包，不直接接触 GORM。
package tx

import (
	"context"

	"github.com/aegispanel/aegis/internal/pkg/db"
	"gorm.io/gorm"
)

// Manager 开启事务，并在提交后执行登记的函数。
type Manager struct {
	db *db.DB
}

func NewManager(d *db.DB) *Manager { return &Manager{db: d} }

// Do 在事务里执行 fn。ctx 里已有事务时直接加入，不再嵌套开启；
// 只有最外层的 Do 提交，提交成功后按登记顺序执行 AfterCommit 的函数。
func (m *Manager) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	inner := context.WithValue(ctx, inDoKey{}, true)
	if db.InTx(ctx) {
		return fn(inner)
	}
	var st *db.TxState
	err := m.db.Base().WithContext(ctx).Transaction(func(t *gorm.DB) error {
		st = db.NewTxState(t)
		return fn(db.WithTxState(inner, st))
	})
	if err != nil {
		return err
	}
	after := context.WithoutCancel(ctx)
	for _, h := range st.Hooks() {
		h(after)
	}
	return nil
}

// DoAsyncCommit 同 Do，但自己开的事务不等 WAL 落盘就返回（SET LOCAL synchronous_commit = off）：只给监控类写入用
// （心跳、对端重传、在线来源、用量画像、认证来源、防御小时统计）。代价是整机断电时丢最后零点几秒（wal_writer_delay
// 的三倍以内）已经回给调用方的提交；不会写坏数据。钱、流量记账、配额、订单的写入一律用 Do。
// ctx 里已有事务时原样加入、不改设置：外层事务提交照旧等落盘，不会因为里面调了监控写入就变成异步提交。
// 12-10 生产：共用盘每次写等约 37 ms，每分钟几十台服务器的上报同时提交、排队等 fsync，监控写入成批变成慢 SQL。
func (m *Manager) DoAsyncCommit(ctx context.Context, fn func(ctx context.Context) error) error {
	if db.InTx(ctx) {
		return m.Do(ctx, fn)
	}
	return m.Do(ctx, func(ctx context.Context) error {
		if err := m.db.Conn(ctx).Exec(`SET LOCAL synchronous_commit = off`).Error; err != nil {
			return err
		}
		return fn(ctx)
	})
}

type inDoKey struct{}

// InTx 报告 ctx 是否在某个 Manager.Do 的回调里（事务还没提交）。
// 只认 Do 打的标记：测试用的整例回滚事务（testkit.TxCtx）本身不算，在它里面直接调的代码视为不在事务里。
// 给「不能在事务里调用」的方法（要联网的渠道调用等）与「必须在事务里调用」的方法（持有到提交的咨询锁，如
// commission 的 LockForDeletion）做入口断言用。
func InTx(ctx context.Context) bool {
	v, _ := ctx.Value(inDoKey{}).(bool)
	return v
}

// AfterCommit 登记事务提交后执行的函数；回滚时丢弃。key 非空时同一事务内按 key 去重。
// ctx 里没有事务时立即执行（数据已经落库）。
func AfterCommit(ctx context.Context, key string, fn func(ctx context.Context)) {
	if !db.AddHook(ctx, key, fn) {
		fn(context.WithoutCancel(ctx))
	}
}
