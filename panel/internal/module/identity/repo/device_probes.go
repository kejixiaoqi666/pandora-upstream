package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DeviceProbeRow 是一行设备特征（团伙计算用）。
type DeviceProbeRow struct {
	UserID uuid.UUID `gorm:"column:user_id"`
	Device string    `gorm:"column:device"`
	IPHash []byte    `gorm:"column:ip_hash"`
	IPEnc  []byte    `gorm:"column:ip_enc"`
	LastAt time.Time `gorm:"column:last_at"`
}

// TouchDeviceProbe 给已有的（用户, 设备, IP）记一次：last_at、次数、IP 密文更新；返回是否命中已有行。
func (r *Repo) TouchDeviceProbe(ctx context.Context, userID uuid.UUID, device string, ipHash, ipEnc []byte, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE user_device_probes SET last_at = GREATEST(last_at, ?), hits = hits + 1, ip_enc = ?
		  WHERE user_id = ? AND device = ? AND ip_hash = ?`,
		at, ipEnc, userID, device, ipHash)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// InsertDeviceProbe 新记一行；这个用户已有 maxPerUser 行时不记（返回 false），并发撞主键时按已有处理。
func (r *Repo) InsertDeviceProbe(ctx context.Context, userID uuid.UUID, device string, ipHash, ipEnc []byte, at time.Time, maxPerUser int) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`INSERT INTO user_device_probes (user_id, device, ip_hash, ip_enc, first_at, last_at)
		 SELECT ?, ?, ?, ?, ?, ?
		  WHERE (SELECT count(*) FROM user_device_probes WHERE user_id = ?) < ?
		 ON CONFLICT (user_id, device, ip_hash) DO NOTHING`,
		userID, device, ipHash, ipEnc, at, at, userID, maxPerUser)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// DeviceProbesSince 取 since 之后出现过的设备特征，新的在前、最多 limit 行。
func (r *Repo) DeviceProbesSince(ctx context.Context, since time.Time, limit int) ([]DeviceProbeRow, error) {
	var rows []DeviceProbeRow
	err := r.d.Conn(ctx).Raw(
		`SELECT user_id, device, ip_hash, ip_enc, last_at FROM user_device_probes
		  WHERE last_at > ? ORDER BY last_at DESC LIMIT ?`, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if rows == nil {
		return []DeviceProbeRow{}, nil
	}
	return rows, nil
}

// PurgeDeviceProbes 分批删 last_at 早于 before 的设备特征（保留期任务用）。
func (r *Repo) PurgeDeviceProbes(ctx context.Context, before time.Time, batch int) (int, error) {
	res := r.d.Conn(ctx).Exec(
		`DELETE FROM user_device_probes WHERE ctid IN (
		   SELECT ctid FROM user_device_probes WHERE last_at < ? ORDER BY last_at LIMIT ?)`, before, batch)
	if res.Error != nil {
		return 0, mapErr(res.Error)
	}
	return int(res.RowsAffected), nil
}

// DeleteUserDeviceProbes 删一个用户的全部设备特征（彻底删除用户时）。
func (r *Repo) DeleteUserDeviceProbes(ctx context.Context, userID uuid.UUID) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM user_device_probes WHERE user_id = ?`, userID)
	if res.Error != nil {
		return 0, mapErr(res.Error)
	}
	return res.RowsAffected, nil
}
