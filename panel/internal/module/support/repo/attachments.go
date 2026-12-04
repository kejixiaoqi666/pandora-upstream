package repo

// 工单图片附件（迁移 00136）。元数据与字节分两张表：除了 AttachmentBlob，这里的读都不碰 ticket_attachment_blobs。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/model"
)

// InsertAttachment 插入一张附件的元数据与字节（两条 INSERT，调用方在事务里），回填 ID 与 CreatedAt。
func (r *Repo) InsertAttachment(ctx context.Context, a *model.Attachment, data, thumb []byte) error {
	if err := r.d.Conn(ctx).Create(a).Error; err != nil {
		return mapErr(err)
	}
	return mapErr(r.d.Conn(ctx).Exec(
		`INSERT INTO ticket_attachment_blobs (attachment_id, data, thumb) VALUES (?, ?, ?)`, a.ID, data, thumb).Error)
}

// RoundCounts 数一张工单的附件：round 是最后一条客服公开回复之后用户上传的（含还没发出的；没有客服回复过就从头算；
// 客服传的图不占用户这一轮），total 是这张工单现有的全部附件（用户与客服的都算）。调用方先锁住工单行，并发上传才数得准。
func (r *Repo) RoundCounts(ctx context.Context, ticketID uuid.UUID) (round, total int64, err error) {
	var out struct {
		Round int64 `gorm:"column:round"`
		Total int64 `gorm:"column:total"`
	}
	err = r.d.Conn(ctx).Raw(`
SELECT count(*) FILTER (WHERE a.user_id IS NOT NULL AND a.created_at > coalesce((
         SELECT max(m.created_at) FROM ticket_messages m
          WHERE m.ticket_id = ? AND m.author_kind = 'agent'), '-infinity')) AS round,
       count(*) AS total
  FROM ticket_attachments a
 WHERE a.ticket_id = ?`, ticketID, ticketID).Scan(&out).Error
	return out.Round, out.Total, mapErr(err)
}

// CountStaged 数这个用户建单前上传、还没随建单发出的附件（ticket_id 为空）。
func (r *Repo) CountStaged(ctx context.Context, userID uuid.UUID) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(
		`SELECT count(*) FROM ticket_attachments WHERE user_id = ? AND ticket_id IS NULL`, userID).Scan(&n).Error
	return n, mapErr(err)
}

// Uploader 是附件的上传人：用户（user_id）或客服（admin_id）。
type Uploader struct {
	ID    uuid.UUID
	Admin bool
}

// AttachToMessage 把这个上传人还没发出的附件挂到一条消息上，返回挂上的张数（调用方核对等于 len(ids)）。
// staged 为真时只认建单前上传的（ticket_id 为空，挂上时补上工单）；为假时只认传在这张工单上的。
func (r *Repo) AttachToMessage(ctx context.Context, ids []uuid.UUID, by Uploader, ticketID, messageID uuid.UUID, staged bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	owner := `user_id`
	if by.Admin {
		owner = `admin_id`
	}
	q := `UPDATE ticket_attachments SET ticket_id = ?, message_id = ?
 WHERE id IN ? AND ` + owner + ` = ? AND message_id IS NULL AND `
	args := []any{ticketID, messageID, ids, by.ID}
	if staged {
		q += `ticket_id IS NULL`
	} else {
		q += `ticket_id = ?`
		args = append(args, ticketID)
	}
	res := r.d.Conn(ctx).Exec(q, args...)
	return res.RowsAffected, mapErr(res.Error)
}

// TicketAttachments 一张工单里已随消息发出的附件（只读元数据），按消息、上传时间、id 升序。
func (r *Repo) TicketAttachments(ctx context.Context, ticketID uuid.UUID) ([]model.Attachment, error) {
	var out []model.Attachment
	q := `SELECT a.* FROM ticket_attachments a WHERE a.ticket_id = ? AND a.message_id IS NOT NULL ORDER BY a.message_id, a.created_at, a.id`
	if err := r.d.Conn(ctx).Raw(q, ticketID).Scan(&out).Error; err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// Blob 是下载用的图片字节。
type Blob struct {
	Mime string `gorm:"column:mime"`
	Data []byte `gorm:"column:data"`
}

// AttachmentBlob 按工单与附件 id 取图片字节（thumb 为真取缩略图；缩略图格式不入库，mime 留空由 service 按文件头认）。
// owner 非 nil（用户端）时只取这个用户自己工单里的；只取已随消息发出的。不存在回 false。
func (r *Repo) AttachmentBlob(ctx context.Context, ticketID, attID uuid.UUID, owner *uuid.UUID, thumb bool) (Blob, bool, error) {
	col, mime := "b.data", "a.mime"
	if thumb {
		col, mime = "b.thumb", "''" // 格式由 service 按文件头认
	}
	q := `SELECT ` + mime + ` AS mime, ` + col + ` AS data
  FROM ticket_attachments a
  JOIN tickets t ON t.id = a.ticket_id
  JOIN ticket_messages m ON m.id = a.message_id
  JOIN ticket_attachment_blobs b ON b.attachment_id = a.id
 WHERE a.id = ? AND a.ticket_id = ?
   AND NOT EXISTS (SELECT 1 FROM ticket_message_revisions r WHERE r.message_id = m.id AND r.withdrawn)`
	args := []any{attID, ticketID}
	if owner != nil {
		q += ` AND t.user_id = ?`
		args = append(args, *owner)
	}
	var rows []Blob
	if err := r.d.Conn(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return Blob{}, false, mapErr(err)
	}
	if len(rows) == 0 {
		return Blob{}, false, nil
	}
	return rows[0], true, nil
}

// SweepResolvedBefore 删已解决（resolved，含用户关闭、撤回、自动）且解决时间早于 before 的工单的附件，最多 limit 张。
func (r *Repo) SweepResolvedBefore(ctx context.Context, before time.Time, limit int) (int64, error) {
	return r.sweep(ctx, `SELECT a.id FROM ticket_attachments a JOIN tickets t ON t.id = a.ticket_id
 WHERE t.status = 'resolved' AND t.resolved_at < ? ORDER BY a.id LIMIT ?`, before, limit)
}

// SweepPending 删上传早于 before、还没随消息发出的附件，最多 limit 张。
func (r *Repo) SweepPending(ctx context.Context, before time.Time, limit int) (int64, error) {
	return r.sweep(ctx, `SELECT id FROM ticket_attachments WHERE message_id IS NULL AND created_at < ? ORDER BY created_at LIMIT ?`, before, limit)
}

// SweepUsers 删这些用户的全部附件（已注销的用户），最多 limit 张。
func (r *Repo) SweepUsers(ctx context.Context, userIDs []uuid.UUID, limit int) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	return r.sweep(ctx, `SELECT id FROM ticket_attachments WHERE user_id IN ? ORDER BY id LIMIT ?`, userIDs, limit)
}

// AttachmentOwners 有附件的用户（去重，按 id 升序，在 after 之后最多 limit 个），对账任务按页查注销状态用。
func (r *Repo) AttachmentOwners(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`SELECT DISTINCT user_id FROM ticket_attachments WHERE user_id > ? ORDER BY user_id LIMIT ?`,
		after, limit).Scan(&out).Error
	return out, mapErr(err)
}

// BlobBytes 附件字节表连同 TOAST 的占用（字节），给对账任务观测体积。
func (r *Repo) BlobBytes(ctx context.Context) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(`SELECT pg_total_relation_size('ticket_attachment_blobs')`).Scan(&n).Error
	return n, mapErr(err)
}

func (r *Repo) sweep(ctx context.Context, pick string, args ...any) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM ticket_attachments WHERE id IN (`+pick+`)`, args...)
	return res.RowsAffected, mapErr(res.Error)
}
