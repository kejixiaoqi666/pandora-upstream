package service

// 附件对账（定时任务 support:attachments_sweep）：已解决满 7 天的工单删图（关单不再立刻删），
// 每类一轮最多 SweepBatch 张，剩下的下一轮接着删；最后看一眼字节表的体积，超过 alertBytes（缺省 AttachmentAlertBytes）记系统告警。

import (
	"context"

	"github.com/google/uuid"
	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// AttachmentAlerts 是附件存储的告警出口（notify 的系统告警，由 app 装配适配器实现）。
type AttachmentAlerts interface {
	// AttachmentStorageHigh 记一条「工单图片占用过大」的告警；同一天只记一条（去重在 notify）。
	AttachmentStorageHigh(ctx context.Context, bytes int64) error
}

// UseAttachmentAlerts 接上附件存储告警（启动装配时调用）。
func (s *Service) UseAttachmentAlerts(a AttachmentAlerts) { s.alerts = a }

// SweepResult 是一轮对账删掉的张数与字节表体积。
type SweepResult struct {
	Resolved, Pending, DeletedUsers int64
	BlobBytes                       int64
}

// ownerPage 是按页查注销状态时一页的用户数。
const ownerPage = 500

// SweepAttachments 删掉不该还在的附件：已解决满 ResolvedAttachmentTTL 仍没重开的、
// 上传超过 PendingAttachmentTTL 还没发出的、已注销用户的。系统动作，不写审计（附件本身不是证据）。
func (s *Service) SweepAttachments(ctx context.Context) (SweepResult, error) {
	var r SweepResult
	var err error
	now := s.now()
	if r.Resolved, err = s.repo.SweepResolvedBefore(ctx, now.Add(-ResolvedAttachmentTTL), SweepBatch); err != nil {
		return r, err
	}
	if r.Pending, err = s.repo.SweepPending(ctx, now.Add(-PendingAttachmentTTL), SweepBatch); err != nil {
		return r, err
	}
	if r.DeletedUsers, err = s.sweepDeletedUsers(ctx); err != nil {
		return r, err
	}
	if r.BlobBytes, err = s.repo.BlobBytes(ctx); err != nil {
		return r, err
	}
	if r.BlobBytes > s.alertBytes {
		plog.From(ctx).Warn("ticket attachments storage high", zap.Int64("bytes", r.BlobBytes))
		if s.alerts != nil {
			if err := s.alerts.AttachmentStorageHigh(ctx, r.BlobBytes); err != nil {
				return r, err
			}
		}
	}
	return r, nil
}

// sweepDeletedUsers 按页翻有附件的用户，问 identity 哪些已注销，删他们的附件。
func (s *Service) sweepDeletedUsers(ctx context.Context) (int64, error) {
	var total int64
	after := uuid.Nil
	for total < SweepBatch {
		owners, err := s.repo.AttachmentOwners(ctx, after, ownerPage)
		if err != nil {
			return total, err
		}
		if len(owners) == 0 {
			return total, nil
		}
		gone, err := s.users.DeletedUserIDs(ctx, owners)
		if err != nil {
			return total, err
		}
		n, err := s.repo.SweepUsers(ctx, gone, SweepBatch-int(total))
		if err != nil {
			return total, err
		}
		total += n
		if len(owners) < ownerPage {
			return total, nil
		}
		after = owners[len(owners)-1]
	}
	return total, nil
}
