package repo

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/report/model"
)

const integrityCols = `code, count, sample::text AS sample, checked_at, failing_since, alerted_count,
	acked_count, acked_sample::text AS acked_sample, acked_at`

// LockIntegrityCheck 按代号读一项巡检结果并加行锁（FOR UPDATE）；还没有行时回 false。
// 巡检任务 asynq Unique 防叠跑，行锁防手动重跑、后台「已确认」与它并发；首次写入的竞态由 SaveIntegrityCheck 的 upsert 兜底。
func (r *Repo) LockIntegrityCheck(ctx context.Context, code string) (model.IntegrityCheck, bool, error) {
	var out []model.IntegrityCheck
	err := r.d.Conn(ctx).Raw(`SELECT `+integrityCols+` FROM integrity_checks WHERE code = ? FOR UPDATE`, code).Scan(&out).Error
	if err != nil {
		return model.IntegrityCheck{}, false, mapErr(err)
	}
	if len(out) == 0 {
		return model.IntegrityCheck{}, false, nil
	}
	return out[0], true, nil
}

// SaveIntegrityCheck 按代号覆盖写一项巡检结果（连同确认的三列）。
func (r *Repo) SaveIntegrityCheck(ctx context.Context, c model.IntegrityCheck) error {
	ackedSample := c.AckedSample
	if ackedSample == "" {
		ackedSample = "[]"
	}
	return mapErr(r.d.Conn(ctx).Exec(`
		INSERT INTO integrity_checks (code, count, sample, checked_at, failing_since, alerted_count, acked_count, acked_sample, acked_at)
		VALUES (?, ?, CAST(? AS jsonb), ?, ?, ?, ?, CAST(? AS jsonb), ?)
		ON CONFLICT (code) DO UPDATE SET
		  count = EXCLUDED.count,
		  sample = EXCLUDED.sample,
		  checked_at = EXCLUDED.checked_at,
		  failing_since = EXCLUDED.failing_since,
		  alerted_count = EXCLUDED.alerted_count,
		  acked_count = EXCLUDED.acked_count,
		  acked_sample = EXCLUDED.acked_sample,
		  acked_at = EXCLUDED.acked_at`,
		c.Code, c.Count, c.Sample, c.CheckedAt, c.FailingSince, c.AlertedCount, c.AckedCount, ackedSample, c.AckedAt).Error)
}

// SetIntegrityAck 写一项的确认：at 非空时确认到这一行此刻的违例数与样例，为空时清掉确认。调用方先 LockIntegrityCheck。
func (r *Repo) SetIntegrityAck(ctx context.Context, code string, at *time.Time) error {
	if at == nil {
		return mapErr(r.d.Conn(ctx).Exec(`
			UPDATE integrity_checks SET acked_count = 0, acked_sample = '[]'::jsonb, acked_at = NULL WHERE code = ?`, code).Error)
	}
	return mapErr(r.d.Conn(ctx).Exec(`
		UPDATE integrity_checks SET acked_count = count, acked_sample = sample, acked_at = ? WHERE code = ?`, *at, code).Error)
}

// IntegrityChecks 读全部巡检结果（每项一行，几行），按代号排。
func (r *Repo) IntegrityChecks(ctx context.Context) ([]model.IntegrityCheck, error) {
	var out []model.IntegrityCheck
	err := r.d.Conn(ctx).Raw(`SELECT ` + integrityCols + ` FROM integrity_checks ORDER BY code`).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}
