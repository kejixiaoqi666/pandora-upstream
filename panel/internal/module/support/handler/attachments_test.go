package handler

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/imagesafe"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// attSvc 是附件用例的桩：记下收到的参数。
type attSvc struct {
	fakeSvc
	gotRaw    []byte
	gotThumbB []byte
	gotTicket *uuid.UUID
	uploads   int
	gotThumb  bool
	gotIDs    []uuid.UUID
	blob      service.AttachmentBlob
	blobErr   error
	admin     bool
}

func (s *attSvc) UploadAttachment(_ context.Context, ticketID *uuid.UUID, in service.ImageUpload) (service.Upload, error) {
	s.uploads++
	s.gotTicket, s.gotRaw, s.gotThumbB = ticketID, in.Data, in.Thumb
	return service.Upload{Attachment: service.Attachment{ID: uuid.New(), Mime: imagesafe.MimeJPEG, Width: 4, Height: 3, Size: 9,
		ThumbWidth: 4, ThumbHeight: 3}, Remaining: 9}, nil
}

func (s *attSvc) AdminUploadAttachment(_ context.Context, ticketID uuid.UUID, in service.ImageUpload) (service.Upload, error) {
	s.uploads++
	s.admin, s.gotTicket, s.gotRaw, s.gotThumbB = true, &ticketID, in.Data, in.Thumb
	return service.Upload{Attachment: service.Attachment{ID: uuid.New(), Mime: imagesafe.MimeJPEG, Width: 4, Height: 3, Size: 9,
		ThumbWidth: 4, ThumbHeight: 3}, Remaining: 9}, nil
}

func (s *attSvc) AgentReply(_ context.Context, in service.AgentReplyInput) error {
	s.gotIDs = in.AttachmentIDs
	return nil
}

func (s *attSvc) MyAttachment(_ context.Context, _, _ uuid.UUID, thumb bool) (service.AttachmentBlob, error) {
	s.gotThumb = thumb
	return s.blob, s.blobErr
}

func (s *attSvc) AdminAttachment(_ context.Context, _, _ uuid.UUID, thumb bool) (service.AttachmentBlob, error) {
	s.admin, s.gotThumb = true, thumb
	return s.blob, s.blobErr
}

func (s *attSvc) UserReply(_ context.Context, _ uuid.UUID, _ string, ids []uuid.UUID, _ service.ReplyFunc) error {
	s.gotIDs = ids
	return nil
}

func multipartBody(t *testing.T, field string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	// 先放一个无关字段，确认只认 file
	if err := w.WriteField("note", "x"); err != nil {
		t.Fatal(err)
	}
	fw, err := w.CreateFormFile(field, "../../evil.svg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = w.Close()
	return &b, w.FormDataContentType()
}

// multipartParts 按顺序拼几个文件部分（名字、内容成对）。
func multipartParts(t *testing.T, parts ...string) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for i := 0; i+1 < len(parts); i += 2 {
		fw, err := w.CreateFormFile(parts[i], "x.webp")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte(parts[i+1]))
	}
	_ = w.Close()
	return &b, w.FormDataContentType()
}

func doUpload(s Service, path string, body *bytes.Buffer, ctype string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", ctype)
	w := httptest.NewRecorder()
	newEngine(s, false, nil).ServeHTTP(w, req)
	return w
}

func TestUploadPassesBytesAndShape(t *testing.T) {
	s := &attSvc{}
	tid := uuid.New()
	body, ct := multipartBody(t, "file", []byte("PIXELS"))
	w := doUpload(s, "/v1/support/tickets/"+tid.String()+"/attachments", body, ct)
	mustStatus(t, w, http.StatusCreated)
	if string(s.gotRaw) != "PIXELS" || s.gotTicket == nil || *s.gotTicket != tid {
		t.Fatalf("raw=%q ticket=%v", s.gotRaw, s.gotTicket)
	}
	keysExactly(t, obj(t, w.Body.Bytes()), []string{"id", "mime", "width", "height", "size", "thumb_width", "thumb_height", "remaining"})

	body, ct = multipartBody(t, "file", []byte("P"))
	mustStatus(t, doUpload(s, "/v1/support/attachments", body, ct), http.StatusCreated)
	if s.gotTicket != nil || s.gotThumbB != nil {
		t.Fatal("建单前暂存不该带工单；没传缩略图就不该有")
	}

	// 带缩略图：两部分都交给 service，同名重复的只认第一个
	body, ct = multipartParts(t, "thumb", "SMALL", "file", "BIG", "file", "AGAIN", "thumb", "AGAIN")
	mustStatus(t, doUpload(s, "/v1/support/attachments", body, ct), http.StatusCreated)
	if string(s.gotRaw) != "BIG" || string(s.gotThumbB) != "SMALL" {
		t.Fatalf("raw=%q thumb=%q", s.gotRaw, s.gotThumbB)
	}
}

// 后台客服上传：同样的 multipart 与响应形状，走 AdminUploadAttachment；客服回复带 attachment_ids。
func TestAdminUploadAndReplyIDs(t *testing.T) {
	s := &attSvc{}
	e := newEngine(s, true, nil)
	tid := uuid.New()
	body, ct := multipartBody(t, "file", []byte("PIXELS"))
	req := httptest.NewRequest(http.MethodPost, "/v1/tickets/"+tid.String()+"/attachments", body)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	mustStatus(t, w, http.StatusCreated)
	if !s.admin || string(s.gotRaw) != "PIXELS" || s.gotTicket == nil || *s.gotTicket != tid {
		t.Fatalf("admin=%v raw=%q ticket=%v", s.admin, s.gotRaw, s.gotTicket)
	}
	keysExactly(t, obj(t, w.Body.Bytes()), []string{"id", "mime", "width", "height", "size", "thumb_width", "thumb_height", "remaining"})

	path := "/v1/tickets/" + tid.String() + "/reply"
	id := uuid.New()
	mustStatus(t, do(e, http.MethodPost, path, `{"body":"","attachment_ids":["`+id.String()+`"]}`), http.StatusOK)
	if len(s.gotIDs) != 1 || s.gotIDs[0] != id {
		t.Fatalf("ids %v", s.gotIDs)
	}
	mustStatus(t, do(e, http.MethodPost, path, `{"body":"x","attachment_ids":["bad"]}`), http.StatusUnprocessableEntity)
}

func TestUploadRejectsBeforeService(t *testing.T) {
	s := &attSvc{}
	path := "/v1/support/tickets/" + uuid.New().String() + "/attachments"
	// 没有 file 部分
	body, ct := multipartBody(t, "other", []byte("x"))
	mustStatus(t, doUpload(s, path, body, ct), http.StatusUnprocessableEntity)
	// 不是 multipart
	mustStatus(t, doUpload(s, path, bytes.NewBufferString(`{"a":1}`), "application/json"), http.StatusBadRequest)
	// 只有缩略图没有图：422
	body, ct = multipartParts(t, "thumb", "x")
	mustStatus(t, doUpload(s, path, body, ct), http.StatusUnprocessableEntity)
	// 超过图的上限：413，不交给 service
	body, ct = multipartBody(t, "file", make([]byte, imagesafe.MaxBytes+1))
	mustStatus(t, doUpload(s, path, body, ct), http.StatusRequestEntityTooLarge)
	// 缩略图超限：413
	body, ct = multipartParts(t, "file", "x", "thumb", string(make([]byte, imagesafe.MaxThumbBytes+1)))
	mustStatus(t, doUpload(s, path, body, ct), http.StatusRequestEntityTooLarge)
	// 请求体本身超限（multipart 头之外塞满）
	body, ct = multipartBody(t, "file", make([]byte, maxUploadBody+1))
	mustStatus(t, doUpload(s, path, body, ct), http.StatusRequestEntityTooLarge)
	if s.uploads != 0 {
		t.Fatalf("被拒的请求不该进 service：%d", s.uploads)
	}
}

func TestDownloadHeaders(t *testing.T) {
	for _, admin := range []bool{false, true} {
		s := &attSvc{blob: service.AttachmentBlob{Mime: imagesafe.MimePNG, Data: []byte("PNGDATA")}}
		aid := uuid.New()
		path := "/v1/support/tickets/" + uuid.New().String() + "/attachments/" + aid.String() + "?thumb=1"
		if admin {
			path = "/v1/tickets/" + uuid.New().String() + "/attachments/" + aid.String() + "?thumb=1"
		}
		w := do(newEngine(s, admin, nil), http.MethodGet, path, "")
		mustStatus(t, w, http.StatusOK)
		want := map[string]string{
			"Content-Type":            "image/png",
			"Content-Security-Policy": "default-src 'none'; sandbox",
			"X-Content-Type-Options":  "nosniff",
			"Content-Disposition":     `inline; filename="` + aid.String() + `.png"`,
			"Cache-Control":           "private, no-store",
		}
		for k, v := range want {
			if got := w.Header().Get(k); got != v {
				t.Errorf("admin=%v %s = %q，期望 %q", admin, k, got, v)
			}
		}
		if w.Body.String() != "PNGDATA" || !s.gotThumb || s.admin != admin {
			t.Fatalf("admin=%v body=%q thumb=%v", admin, w.Body, s.gotThumb)
		}
	}
}

func TestDownloadNotFound(t *testing.T) {
	s := &attSvc{blobErr: service.ErrAttachmentGone}
	e := newEngine(s, false, nil)
	base := "/v1/support/tickets/" + uuid.New().String() + "/attachments/"
	mustStatus(t, do(e, http.MethodGet, base+uuid.New().String(), ""), http.StatusNotFound)
	mustStatus(t, do(e, http.MethodGet, base+"not-a-uuid", ""), http.StatusNotFound)
	mustStatus(t, do(e, http.MethodGet, "/v1/support/tickets/x/attachments/"+uuid.New().String(), ""), http.StatusNotFound)
}

func TestReplyAttachmentIDs(t *testing.T) {
	s := &attSvc{}
	e := newEngine(s, false, nil)
	path := "/v1/support/tickets/" + uuid.New().String() + "/reply"
	id := uuid.New()
	mustStatus(t, do(e, http.MethodPost, path, `{"body":"","attachment_ids":["`+id.String()+`"]}`), http.StatusOK)
	if len(s.gotIDs) != 1 || s.gotIDs[0] != id {
		t.Fatalf("ids %v", s.gotIDs)
	}
	mustStatus(t, do(e, http.MethodPost, path, `{"body":"x","attachment_ids":["bad"]}`), http.StatusUnprocessableEntity)
}

// 限流：同一账号每小时 UploadsPerHour 张，第 31 张回 429，且不进 service。
func TestUploadRateLimitPerAccount(t *testing.T) {
	_, rdb := testkit.Redis(t)
	s := &attSvc{}
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	p := authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: authn.AudiencePublic}
	e.Use(func(c *gin.Context) { authn.Set(c, p); c.Next() })
	New(s, ratelimit.New(rdb)).RegisterPublic(e.Group("/v1"), route.Kit{RequireAuth: pass, Idempotency: func(string) gin.HandlerFunc { return pass }})

	send := func() int {
		body, ct := multipartBody(t, "file", []byte("P"))
		req := httptest.NewRequest(http.MethodPost, "/v1/support/attachments", body)
		req.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w.Code
	}
	for i := 0; i < service.UploadsPerHour; i++ {
		if c := send(); c != http.StatusCreated {
			t.Fatalf("第 %d 张 %d", i+1, c)
		}
	}
	if c := send(); c != http.StatusTooManyRequests {
		t.Fatalf("第 %d 张应 429，得 %d", service.UploadsPerHour+1, c)
	}
	if s.uploads != service.UploadsPerHour {
		t.Fatalf("超限的不该进 service：%d", s.uploads)
	}
}
