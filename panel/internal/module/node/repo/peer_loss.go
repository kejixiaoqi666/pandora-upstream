package repo

// 按对端网段的 TCP 重传小时汇总（表 server_peer_loss_hourly，节点模块属主）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// PeerLossAdd 是一个网段在一个心跳节拍内的增量（prefix 为空表示其余网段合计）。
type PeerLossAdd struct {
	Prefix                                        string
	Conns                                         int32
	SegsOut, SegsRetrans, BytesSent, BytesRetrans int64
}

// PeerLossSum 是一个网段在查询窗口内的合计。
type PeerLossSum struct {
	Prefix                                        string `gorm:"column:prefix"`
	ConnsMax                                      int32  `gorm:"column:conns_max"`
	SegsOut, SegsRetrans, BytesSent, BytesRetrans int64
}

// AddPeerLoss 把一拍的增量累加进当前小时（一条多行 upsert）；同一小时同一网段的增量相加，连接数取峰值。
func (r *Repo) AddPeerLoss(ctx context.Context, serverID uuid.UUID, at time.Time, rows []PeerLossAdd) error {
	if len(rows) == 0 {
		return nil
	}
	args := make([]any, 0, len(rows)*7)
	sql := `INSERT INTO server_peer_loss_hourly (server_id, hour, prefix, conns_max, segs_out, segs_retrans, bytes_sent, bytes_retrans) VALUES `
	for i, p := range rows {
		if i > 0 {
			sql += ", "
		}
		sql += "(?, date_trunc('hour', ?::timestamptz), ?, ?, ?, ?, ?, ?)"
		args = append(args, serverID, at, p.Prefix, p.Conns, p.SegsOut, p.SegsRetrans, p.BytesSent, p.BytesRetrans)
	}
	sql += ` ON CONFLICT (server_id, hour, prefix) DO UPDATE SET
		conns_max = GREATEST(server_peer_loss_hourly.conns_max, EXCLUDED.conns_max),
		segs_out = server_peer_loss_hourly.segs_out + EXCLUDED.segs_out,
		segs_retrans = server_peer_loss_hourly.segs_retrans + EXCLUDED.segs_retrans,
		bytes_sent = server_peer_loss_hourly.bytes_sent + EXCLUDED.bytes_sent,
		bytes_retrans = server_peer_loss_hourly.bytes_retrans + EXCLUDED.bytes_retrans`
	return r.d.Conn(ctx).Exec(sql, args...).Error
}

// PeerLossSince 读一台服务器 since 之后（含当前小时）每个网段的合计。
func (r *Repo) PeerLossSince(ctx context.Context, serverID uuid.UUID, since time.Time) ([]PeerLossSum, error) {
	var out []PeerLossSum
	err := r.d.Conn(ctx).Raw(`SELECT prefix, max(conns_max)::int AS conns_max,
		sum(segs_out)::bigint AS segs_out, sum(segs_retrans)::bigint AS segs_retrans,
		sum(bytes_sent)::bigint AS bytes_sent, sum(bytes_retrans)::bigint AS bytes_retrans
		FROM server_peer_loss_hourly WHERE server_id = ? AND hour >= date_trunc('hour', ?::timestamptz)
		GROUP BY prefix`, serverID, since).Scan(&out).Error
	return out, err
}

// TrimPeerLoss 删掉 before 之前的小时汇总，返回删除行数。
func (r *Repo) TrimPeerLoss(ctx context.Context, before time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM server_peer_loss_hourly WHERE hour < ?`, before)
	return res.RowsAffected, res.Error
}
