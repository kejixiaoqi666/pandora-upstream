package handler

// 工单图片附件的 HTTP 入口：用户端上传（带工单 / 建单前暂存）、后台客服上传、用户端与后台下载。
// 上传是 multipart，只认名为 file 的第一个部分，原文不落临时文件；下载的写响应在 image.go。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/imagesafe"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// maxUploadBody 是上传请求体的上限：图片原文上限加 multipart 头的余量（nginx 的这两个路径开 12m）。
const maxUploadBody = imagesafe.MaxInputBytes + 64<<10

// uploadAttachment 用户端在已有工单上传一张图。
func (h *Handler) uploadAttachment(c *gin.Context) {
	id, ok := pathID(c, "工单不存在")
	if !ok {
		return
	}
	h.upload(c, &id)
}

// stageAttachment 用户端建单前上传一张图（建单时随 attachment_ids 挂上）。
func (h *Handler) stageAttachment(c *gin.Context) { h.upload(c, nil) }

func (h *Handler) upload(c *gin.Context, ticketID *uuid.UUID) {
	h.store(c, func(ctx context.Context, raw []byte) (service.Upload, error) {
		return h.svc.UploadAttachment(ctx, ticketID, raw)
	})
}

// adminUploadAttachment 后台客服在一张工单上传一张图（随回复的 attachment_ids 发出）。
func (h *Handler) adminUploadAttachment(c *gin.Context) {
	id, ok := pathID(c, "工单不存在")
	if !ok {
		return
	}
	h.store(c, func(ctx context.Context, raw []byte) (service.Upload, error) {
		return h.svc.AdminUploadAttachment(ctx, id, raw)
	})
}

func (h *Handler) store(c *gin.Context, save func(ctx context.Context, raw []byte) (service.Upload, error)) {
	raw, err := readUpload(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	u, err := save(c.Request.Context(), raw)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, uploadResponse{attachmentDTO: attachmentFrom(u.Attachment), Remaining: u.Remaining})
}

// readUpload 读 multipart 里名为 file 的部分；超限 413，没有 file 部分 422。
func readUpload(c *gin.Context) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadBody)
	mr, err := c.Request.MultipartReader()
	if err != nil {
		return nil, errs.Newf(errs.BadRequest, "请用表单上传图片")
	}
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, errs.Invalid(map[string]string{"file": "请选择图片"})
		}
		if err != nil {
			return nil, uploadErr(err)
		}
		if p.FormName() != "file" {
			_ = p.Close()
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(p, imagesafe.MaxInputBytes+1))
		if err != nil {
			return nil, uploadErr(err)
		}
		if len(raw) > imagesafe.MaxInputBytes {
			return nil, errs.Newf(errs.PayloadTooLarge, "图片太大，请压缩后再传")
		}
		return raw, nil
	}
}

func uploadErr(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return errs.Newf(errs.PayloadTooLarge, "图片太大，请压缩后再传")
	}
	return errs.Newf(errs.BadRequest, "图片上传不完整，请重试")
}

// myAttachment 用户端看自己工单里的一张图（?thumb=1 取缩略图）。
func (h *Handler) myAttachment(c *gin.Context) {
	h.attachment(c, h.svc.MyAttachment)
}

// adminAttachment 后台看一张图。
func (h *Handler) adminAttachment(c *gin.Context) {
	h.attachment(c, h.svc.AdminAttachment)
}

type blobFunc = func(ctx context.Context, ticketID, attID uuid.UUID, thumb bool) (service.AttachmentBlob, error)

func (h *Handler) attachment(c *gin.Context, get blobFunc) {
	id, ok := pathID(c, "图片不存在或已删除")
	if !ok {
		return
	}
	aid, err := uuid.Parse(c.Param("aid"))
	if err != nil {
		httpx.Fail(c, service.ErrAttachmentGone)
		return
	}
	thumb := c.Query("thumb") == "1"
	b, err := get(c.Request.Context(), id, aid, thumb)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ext := ".jpg"
	if b.Mime == imagesafe.MimePNG {
		ext = ".png"
	}
	writeImage(c, aid.String()+ext, b)
}

// limitUpload 是按登录账号的上传限流（每小时 service.UploadsPerHour 张）；排在 RequireAuth 之后。
func (h *Handler) limitUpload() gin.HandlerFunc {
	rule := ratelimit.FixedWindow("ticket_attachment", service.UploadsPerHour, time.Hour)
	return func(c *gin.Context) {
		if h.lim == nil {
			c.Next()
			return
		}
		ctx := c.Request.Context()
		p, ok := authn.From(ctx)
		if !ok {
			httpx.Fail(c, errs.New(errs.Unauthorized))
			return
		}
		if err := h.lim.Allow(ctx, rule, p.UserID.String()); err != nil {
			httpx.Fail(c, err)
			return
		}
		c.Next()
	}
}

// attachmentIDs 解析请求里的 attachment_ids；格式不对按失效处理。
func attachmentIDs(raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, errs.Invalid(map[string]string{"attachment_ids": "有图片已失效，请重新上传"})
		}
		out = append(out, id)
	}
	return out, nil
}
