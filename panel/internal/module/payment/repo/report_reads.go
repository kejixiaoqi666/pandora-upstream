package repo

import (
	"context"
	"time"
)

// StuckCallbackCount 数收到早于 receivedBefore、仍未处理（processing_status = pending）的支付回调。
func (r *Repo) StuckCallbackCount(ctx context.Context, receivedBefore time.Time) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(
		`SELECT count(*) FROM payment_events WHERE processing_status = 'pending' AND received_at < ?`,
		receivedBefore,
	).Scan(&n).Error
	if err != nil {
		return 0, mapErr(err)
	}
	return n, nil
}

// OnlinePaymentRhythmRow 是一段时间里在线渠道收款的节奏：笔数、最近一笔、相邻两笔之间最长隔了多久（秒）。
type OnlinePaymentRhythmRow struct {
	Count      int64
	LastAt     *time.Time
	MaxGapSecs float64
}

// OnlinePaymentRhythm 读 (since, until] 内在线渠道（不含线下收款）的收款节奏，给系统状态的「业务指标」。
// 没有收款时 LastAt 为 nil、MaxGapSecs 为 0；只有一笔时最长间隔也是 0。
func (r *Repo) OnlinePaymentRhythm(ctx context.Context, since, until time.Time) (OnlinePaymentRhythmRow, error) {
	var out OnlinePaymentRhythmRow
	// 聚合总有一行，空时 max 是 NULL：用 Row().Scan 扫进 **time.Time（同 subscription 的 LatestFetchAt）
	err := r.d.Conn(ctx).Raw(`
WITH p AS (
  SELECT pay.paid_at, pay.paid_at - lag(pay.paid_at) OVER (ORDER BY pay.paid_at) AS gap
    FROM payments pay
    JOIN payment_providers pp ON pp.id = pay.provider_id
   WHERE pp.adapter <> 'offline' AND pay.paid_at > ? AND pay.paid_at <= ?
)
SELECT count(*), max(paid_at), COALESCE(EXTRACT(EPOCH FROM max(gap)), 0)::float8 FROM p`,
		since, until,
	).Row().Scan(&out.Count, &out.LastAt, &out.MaxGapSecs)
	if err != nil {
		return OnlinePaymentRhythmRow{}, mapErr(err)
	}
	return out, nil
}
