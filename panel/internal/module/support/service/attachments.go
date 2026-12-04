package service

// 工单图片附件：用户在用户端上传，客服在后台看；已解决满 ResolvedAttachmentTTL 的工单由定时对账 SweepAttachments 删掉
// （关单时不删，重开即取消）。缩放、压缩、缩略图都在浏览器里做完；面板只经 imagesafe 按块核对、剥掉 EXIF 等附加块，
// 不解码、不重新编码（每张几十微秒，人多或恶意狂传也压不垮面板）。
//
// 上限：
//   - 每张工单「最后一条客服回复之后」这个用户最多 RoundImageLimit 张（含已上传还没发出的）；
//     上传时先锁工单行再数，并发上传绕不过去。客服回复后重新计数，系统消息不算。
//   - 每张工单累计 TicketImageLimit 张；建单前暂存的每人 StagedImageLimit 张。
//   - 按账号每小时 UploadsPerHour 张（handler 的限流）。

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/support/model"
	"github.com/aegispanel/aegis/internal/module/support/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/imagesafe"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 附件上限与时限。
const (
	RoundImageLimit  = 10
	TicketImageLimit = 50
	StagedImageLimit = 10
	// UploadsPerHour 是每个账号每小时的上传张数（handler 限流用）
	UploadsPerHour = 30
	// PendingAttachmentTTL：上传后这么久还没随消息发出的附件由对账任务删掉
	PendingAttachmentTTL = time.Hour
	// ResolvedAttachmentTTL：已解决（resolved）满这么久仍没被重开，对账任务删这张单的全部图片（用户 11-11 定 7 天，
	// 配置常量，不进后台设置）。用户回复重开时 resolved_at 清空、再解决时重写，所以重开即取消、再解决重新计时
	ResolvedAttachmentTTL = 7 * 24 * time.Hour
	// AttachmentAlertBytes：附件字节表超过这个体积时对账任务记一条系统告警
	AttachmentAlertBytes = 500 << 20
	// SweepBatch 是对账任务每类一轮最多删的张数
	SweepBatch = 500

	// ActionAttachmentAdded 是上传附件的审计动作（只记 id、尺寸、字节数）
	ActionAttachmentAdded = "ticket.attachment_added"
	ResourceAttachment    = "ticket_attachment"
)

// 附件错误。
var (
	ErrImageRoundLimit  = errs.Newf(errs.Conflict, fmt.Sprintf("客服回复之前最多发 %d 张图片，请等客服回复后再发", RoundImageLimit))
	ErrImageTicketLimit = errs.Newf(errs.Conflict, fmt.Sprintf("这张工单的图片已达 %d 张上限", TicketImageLimit))
	ErrImageStagedLimit = errs.Newf(errs.Conflict, fmt.Sprintf("提交工单最多带 %d 张图片", StagedImageLimit))
	ErrAttachmentGone   = errs.Newf(errs.NotFound, "图片不存在或已删除")
)

// imageErr 把 imagesafe 的错误翻成对外错误；不认识的原样返回（500）。
func imageErr(err error) error {
	switch {
	case errors.Is(err, imagesafe.ErrFormat):
		return errs.Invalid(map[string]string{"file": "只支持 JPG、PNG、WebP 图片"})
	case errors.Is(err, imagesafe.ErrCorrupt):
		return errs.Invalid(map[string]string{"file": "图片已损坏或无法识别"})
	case errors.Is(err, imagesafe.ErrTooBig):
		return errs.Invalid(map[string]string{"file": "图片尺寸太大"})
	case errors.Is(err, imagesafe.ErrTooLarge):
		return errs.Newf(errs.PayloadTooLarge, "图片太大，请压缩后再传")
	case errors.Is(err, imagesafe.ErrRotated), errors.Is(err, errNoThumb):
		return errs.Invalid(map[string]string{"file": "图片没有在浏览器里处理好，请刷新页面后重新上传"})
	}
	return err
}

// Attachment 是一张附件的对外信息（不含字节）。
type Attachment struct {
	ID          uuid.UUID
	Mime        string
	Width       int
	Height      int
	Size        int
	ThumbWidth  int
	ThumbHeight int
}

func attachmentFrom(a model.Attachment) Attachment {
	return Attachment{ID: a.ID, Mime: a.Mime, Width: a.Width, Height: a.Height, Size: a.ByteSize,
		ThumbWidth: a.ThumbWidth, ThumbHeight: a.ThumbHeight}
}

// Upload 是上传的结果：附件与这一轮还能再传的张数（建单前暂存的为暂存还能传的张数）。
type Upload struct {
	Attachment
	Remaining int
}

// AttachmentBlob 是下载的字节。Mime 只会是 image/jpeg、image/png 或 image/webp。
type AttachmentBlob struct {
	Mime string
	Data []byte
}

// ImageUpload 是上传的一张图：Data 是浏览器压好的图，Thumb 是浏览器出的缩略图（旧页面不带）。
type ImageUpload struct {
	Data  []byte
	Thumb []byte
}

// errNoThumb：没带缩略图而图本身又超过缩略图上限（只有旧页面或绕过前端才会这样）。
var errNoThumb = errors.New("support: 缺缩略图")

// checkedImage 是核对后的图与缩略图。
type checkedImage struct {
	imagesafe.Result
	Thumb          []byte
	ThumbW, ThumbH int
}

// checkImage 核对一张上传的图与它的缩略图。没带缩略图时图够小就拿图本身当缩略图。
func checkImage(ctx context.Context, in ImageUpload) (checkedImage, error) {
	img, err := imagesafe.Check(in.Data, imagesafe.Image)
	var th imagesafe.Result
	if err == nil {
		switch {
		case len(in.Thumb) > 0:
			th, err = imagesafe.Check(in.Thumb, imagesafe.Thumb)
		case len(img.Data) <= imagesafe.MaxThumbBytes:
			th = img
		default:
			err = errNoThumb
		}
	}
	if err != nil {
		// 只记大小与原因，不记内容与用户给的文件名
		plog.From(ctx).Info("ticket image rejected", zap.Int("bytes", len(in.Data)), zap.Int("thumb_bytes", len(in.Thumb)), zap.Error(err))
		return checkedImage{}, imageErr(err)
	}
	return checkedImage{Result: img, Thumb: th.Data, ThumbW: th.Width, ThumbH: th.Height}, nil
}

// UploadAttachment 用户端上传一张图片。ticketID 为 nil 是建单前暂存（建单时随 attachment_ids 挂上）。
// 图片在事务外核对（不持锁）；事务里锁工单行再数，超限的不落库。
func (s *Service) UploadAttachment(ctx context.Context, ticketID *uuid.UUID, in ImageUpload) (Upload, error) {
	uid, err := customerUser(ctx)
	if err != nil {
		return Upload{}, err
	}
	img, err := checkImage(ctx, in)
	if err != nil {
		return Upload{}, err
	}
	sum := sha256.Sum256(img.Data)
	a := &model.Attachment{
		TicketID: ticketID, UserID: &uid, Mime: img.Mime, Width: img.Width, Height: img.Height, ByteSize: len(img.Data),
		ThumbWidth: img.ThumbW, ThumbHeight: img.ThumbH, ThumbSize: len(img.Thumb), SHA256: sum[:],
	}
	var remaining int
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if ticketID == nil {
			if err := s.repo.LockUserTickets(ctx, uid); err != nil {
				return err
			}
			n, err := s.repo.CountStaged(ctx, uid)
			if err != nil {
				return err
			}
			if n >= StagedImageLimit {
				return ErrImageStagedLimit
			}
			remaining = StagedImageLimit - int(n) - 1
		} else {
			t, ok, err := s.repo.LockTicket(ctx, *ticketID, &uid)
			if err != nil {
				return err
			}
			if !ok {
				return ErrTicketNotFound
			}
			if err := s.checkWaitForAgent(ctx, t.ID); err != nil {
				return err
			}
			round, total, err := s.repo.RoundCounts(ctx, t.ID)
			if err != nil {
				return err
			}
			if round >= RoundImageLimit {
				return ErrImageRoundLimit
			}
			if total >= TicketImageLimit {
				return ErrImageTicketLimit
			}
			remaining = min(RoundImageLimit-int(round), TicketImageLimit-int(total)) - 1
		}
		if err := s.repo.InsertAttachment(ctx, a, img.Data, img.Thumb); err != nil {
			return err
		}
		data := map[string]any{"width": a.Width, "height": a.Height, "bytes": a.ByteSize, "mime": a.Mime}
		if ticketID != nil {
			data["ticket_id"] = ticketID.String()
		}
		return s.writeAudit(ctx, ActionAttachmentAdded, ResourceAttachment, a.ID, data)
	})
	if err != nil {
		return Upload{}, err
	}
	return Upload{Attachment: attachmentFrom(*a), Remaining: remaining}, nil
}

// AdminUploadAttachment 后台客服在一张工单上传一张图片（随 AgentReply 的 attachment_ids 发出）。
// 客服的图不占用户这一轮的 RoundImageLimit，只受这张工单累计 TicketImageLimit 约束。
func (s *Service) AdminUploadAttachment(ctx context.Context, ticketID uuid.UUID, in ImageUpload) (Upload, error) {
	actor, err := adminUser(ctx)
	if err != nil {
		return Upload{}, err
	}
	img, err := checkImage(ctx, in)
	if err != nil {
		return Upload{}, err
	}
	sum := sha256.Sum256(img.Data)
	a := &model.Attachment{
		TicketID: &ticketID, AdminID: &actor, Mime: img.Mime, Width: img.Width, Height: img.Height, ByteSize: len(img.Data),
		ThumbWidth: img.ThumbW, ThumbHeight: img.ThumbH, ThumbSize: len(img.Thumb), SHA256: sum[:],
	}
	var remaining int
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, ticketID, nil)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		_, total, err := s.repo.RoundCounts(ctx, t.ID)
		if err != nil {
			return err
		}
		if total >= TicketImageLimit {
			return ErrImageTicketLimit
		}
		remaining = min(RoundImageLimit, TicketImageLimit-int(total)) - 1
		if err := s.repo.InsertAttachment(ctx, a, img.Data, img.Thumb); err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionAttachmentAdded, ResourceAttachment, a.ID, map[string]any{
			"width": a.Width, "height": a.Height, "bytes": a.ByteSize, "mime": a.Mime, "ticket_id": ticketID.String(),
		})
	})
	if err != nil {
		return Upload{}, err
	}
	return Upload{Attachment: attachmentFrom(*a), Remaining: remaining}, nil
}

// checkWaitForAgent 开了「须等客服回复」且最后一条公开消息是用户自己的时回 ErrWaitForAgent（与 UserReply 同口径）。
func (s *Service) checkWaitForAgent(ctx context.Context, ticketID uuid.UUID) error {
	rules, err := s.rules(ctx)
	if err != nil {
		return err
	}
	if !rules.WaitForReply {
		return nil
	}
	kind, ok, err := s.repo.LastPublicAuthorKind(ctx, ticketID)
	if err != nil {
		return err
	}
	if ok && kind == AuthorUser {
		return ErrWaitForAgent
	}
	return nil
}

// normalizeAttachmentIDs 去重并检查张数（一条消息最多 RoundImageLimit 张）。
func normalizeAttachmentIDs(ids []uuid.UUID) ([]uuid.UUID, error) {
	seen := make(map[uuid.UUID]struct{}, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) > RoundImageLimit {
		return nil, errs.Invalid(map[string]string{"attachment_ids": fmt.Sprintf("一次最多带 %d 张图片", RoundImageLimit)})
	}
	return out, nil
}

// attach 把附件挂到刚插入的消息上；有一张对不上（不是本人的、已发出的、已过期删掉的、不在这张工单上的）整笔回 422。
func (s *Service) attach(ctx context.Context, ids []uuid.UUID, by repo.Uploader, ticketID, messageID uuid.UUID, staged bool) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := s.repo.AttachToMessage(ctx, ids, by, ticketID, messageID, staged)
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return errs.Invalid(map[string]string{"attachment_ids": "有图片已失效，请重新上传"})
	}
	return nil
}

// attachmentsByMessage 读一张工单已发出的附件，按消息分组（只读元数据）。
func (s *Service) attachmentsByMessage(ctx context.Context, ticketID uuid.UUID) (map[uuid.UUID][]Attachment, error) {
	rows, err := s.repo.TicketAttachments(ctx, ticketID)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]Attachment, len(rows))
	for _, a := range rows {
		if a.MessageID != nil {
			out[*a.MessageID] = append(out[*a.MessageID], attachmentFrom(a))
		}
	}
	return out, nil
}

// withAttachments 给消息填上附件（没有的给空切片）。
func withAttachments(ms []Message, by map[uuid.UUID][]Attachment) []Message {
	for i := range ms {
		ms[i].Attachments = by[ms[i].ID]
		if ms[i].Withdrawn {
			ms[i].Body = ""
			ms[i].Attachments = nil
		}
		if ms[i].Attachments == nil {
			ms[i].Attachments = []Attachment{}
		}
	}
	return ms
}

// MyAttachment 用户端取自己工单里的一张图（thumb 为真取缩略图）。别人的、不存在的、已删的一律 404。
func (s *Service) MyAttachment(ctx context.Context, ticketID, attID uuid.UUID, thumb bool) (AttachmentBlob, error) {
	uid, err := customerUser(ctx)
	if err != nil {
		return AttachmentBlob{}, err
	}
	return s.blob(ctx, ticketID, attID, &uid, thumb)
}

// AdminAttachment 后台取一张图（后台不分权限，能进后台就能看）。
func (s *Service) AdminAttachment(ctx context.Context, ticketID, attID uuid.UUID, thumb bool) (AttachmentBlob, error) {
	if _, err := adminUser(ctx); err != nil {
		return AttachmentBlob{}, err
	}
	return s.blob(ctx, ticketID, attID, nil, thumb)
}

func (s *Service) blob(ctx context.Context, ticketID, attID uuid.UUID, owner *uuid.UUID, thumb bool) (AttachmentBlob, error) {
	b, ok, err := s.repo.AttachmentBlob(ctx, ticketID, attID, owner, thumb)
	if err != nil {
		return AttachmentBlob{}, err
	}
	if !ok {
		return AttachmentBlob{}, ErrAttachmentGone
	}
	if thumb {
		// 缩略图格式不入库：浏览器出的是 WebP（Canvas 兜底出 JPEG），小图拿图本身，旧数据是 JPEG，按文件头认
		b.Mime = imagesafe.Sniff(b.Data)
	}
	if b.Mime != imagesafe.MimeJPEG && b.Mime != imagesafe.MimePNG && b.Mime != imagesafe.MimeWebP {
		return AttachmentBlob{}, errs.Wrap(errs.Internal, fmt.Errorf("support: 附件格式异常 %q", b.Mime))
	}
	return AttachmentBlob{Mime: b.Mime, Data: b.Data}, nil
}
