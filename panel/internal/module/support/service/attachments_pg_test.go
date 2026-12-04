package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/imagesafe"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 测试图都在这里现画，虚构数据。

func testJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// 尾部夹带 HTML：输出里不该有
	b.WriteString("<script>alert(1)</script>")
	return b.Bytes()
}

func testPNGAlpha(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+3] = 200, 100
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// bombPNG 只有一个声称 w×h 的 IHDR 和 IEND，没有像素。
func bombPNG(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	b.WriteString("IHDR")
	b.Write(ihdr)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...)))
	b.Write([]byte{0, 0, 0, 0})
	b.WriteString("IEND")
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE([]byte("IEND")))
	return b.Bytes()
}

type fakeAttachmentAlerts struct{ got []int64 }

func (f *fakeAttachmentAlerts) AttachmentStorageHigh(_ context.Context, n int64) error {
	f.got = append(f.got, n)
	return nil
}

func (e *env) countAtt(t *testing.T, ctx context.Context, where string, args ...any) int {
	t.Helper()
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_attachments WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) countBlobsOf(t *testing.T, ctx context.Context, ticketID uuid.UUID) int {
	t.Helper()
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_attachment_blobs b WHERE NOT EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.id = b.attachment_id)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustUpload(t *testing.T, s *Service, ctx context.Context, ticketID *uuid.UUID, raw []byte) Upload {
	t.Helper()
	u, err := s.UploadAttachment(ctx, ticketID, ImageUpload{Data: raw})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newTicket(t *testing.T, e *env, uctx context.Context) Ticket {
	t.Helper()
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody(randHex(6))})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// 上传：按块核对、去掉夹带内容（不重新编码）；建单与回复挂上；详情只给元数据。
func TestPGAttachmentUploadAttachAndShow(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)

	staged := mustUpload(t, e.svc, uctx, nil, testJPEG(t))
	if staged.Mime != imagesafe.MimeJPEG || staged.Width != 16 || staged.Height != 12 || staged.Remaining != StagedImageLimit-1 {
		t.Fatalf("staged %+v", staged)
	}
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("img"), AttachmentIDs: []uuid.UUID{staged.ID, staged.ID}})
	if err != nil {
		t.Fatal(err)
	}
	png := mustUpload(t, e.svc, uctx, &tk.ID, testPNGAlpha(t))
	if png.Mime != imagesafe.MimePNG {
		t.Fatalf("带透明应存 PNG：%s", png.Mime)
	}
	// 只有图片、正文为空也能回复
	if err := e.svc.UserReply(uctx, tk.ID, "  ", []uuid.UUID{png.ID}, nil); err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Messages) != 2 || len(d.Messages[0].Attachments) != 1 || d.Messages[0].Attachments[0].ID != staged.ID ||
		len(d.Messages[1].Attachments) != 1 || d.Messages[1].Body != "" {
		t.Fatalf("消息附件不对：%+v", d.Messages)
	}
	// 没图又没字仍拒
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "", nil, nil), errs.ValidationFailed)

	b, err := e.svc.MyAttachment(uctx, tk.ID, staged.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if b.Mime != imagesafe.MimeJPEG || !bytes.HasPrefix(b.Data, []byte{0xFF, 0xD8}) || bytes.Contains(b.Data, []byte("<script>")) {
		t.Fatal("下载的字节应是 JPEG，不带夹带内容")
	}
	// 没带缩略图、图又够小：缩略图就是图本身
	th, err := e.svc.MyAttachment(uctx, tk.ID, png.ID, true)
	if err != nil || th.Mime != imagesafe.MimePNG || imagesafe.Sniff(th.Data) != imagesafe.MimePNG {
		t.Fatalf("缩略图应是图本身：%v %s", err, th.Mime)
	}
}

// 挂附件：别人的、已发出的、不在这张工单上的、过多的一律拒，整笔回滚。
func TestPGAttachmentAttachRejects(t *testing.T) {
	e, ctx := newEnv(t)
	user, other := e.mkUser(t, ctx, nil), e.mkUser(t, ctx, nil)
	uctx, octx := asUser(ctx, user), asUser(ctx, other)

	theirs := mustUpload(t, e.svc, octx, nil, testJPEG(t))
	_, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("x"), AttachmentIDs: []uuid.UUID{theirs.ID}})
	mustCode(t, err, errs.ValidationFailed)
	if e.countAtt(t, ctx, "id = ? AND ticket_id IS NULL", theirs.ID) != 1 {
		t.Fatal("别人的附件不该被挂走")
	}

	tk := newTicket(t, e, uctx)
	tk2 := newTicket(t, e, uctx)
	onOther := mustUpload(t, e.svc, uctx, &tk2.ID, testJPEG(t))
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "x", []uuid.UUID{onOther.ID}, nil), errs.ValidationFailed)
	// 建单暂存的不能拿去回复
	st := mustUpload(t, e.svc, uctx, nil, testJPEG(t))
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "x", []uuid.UUID{st.ID}, nil), errs.ValidationFailed)

	mine := mustUpload(t, e.svc, uctx, &tk.ID, testJPEG(t))
	if err := e.svc.UserReply(uctx, tk.ID, "x", []uuid.UUID{mine.ID}, nil); err != nil {
		t.Fatal(err)
	}
	// 已发出的不能再挂一次
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "x", []uuid.UUID{mine.ID}, nil), errs.ValidationFailed)

	many := make([]uuid.UUID, RoundImageLimit+1)
	for i := range many {
		many[i] = uuid.New()
	}
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "x", many, nil), errs.ValidationFailed)
}

// 下载鉴权：本人能看；别人、未登录、未发出、错工单、用户端主体调后台接口都拿不到。
func TestPGAttachmentDownloadAuth(t *testing.T) {
	e, ctx := newEnv(t)
	user, other := e.mkUser(t, ctx, nil), e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, octx, actx := asUser(ctx, user), asUser(ctx, other), e.asAdmin(ctx, admin)

	tk := newTicket(t, e, uctx)
	sent := mustUpload(t, e.svc, uctx, &tk.ID, testJPEG(t))
	if err := e.svc.UserReply(uctx, tk.ID, "看图", []uuid.UUID{sent.ID}, nil); err != nil {
		t.Fatal(err)
	}
	pending := mustUpload(t, e.svc, uctx, &tk.ID, testJPEG(t))
	otherTk := newTicket(t, e, octx)

	if _, err := e.svc.MyAttachment(uctx, tk.ID, sent.ID, false); err != nil {
		t.Fatalf("本人应能看：%v", err)
	}
	if _, err := e.svc.AdminAttachment(actx, tk.ID, sent.ID, false); err != nil {
		t.Fatalf("后台应能看：%v", err)
	}
	_, err := e.svc.MyAttachment(octx, tk.ID, sent.ID, false)
	mustCode(t, err, errs.NotFound)
	_, err = e.svc.MyAttachment(octx, otherTk.ID, sent.ID, false)
	mustCode(t, err, errs.NotFound)
	_, err = e.svc.MyAttachment(reqid.With(ctx, reqid.New()), tk.ID, sent.ID, false)
	mustCode(t, err, errs.Unauthorized)
	_, err = e.svc.AdminAttachment(uctx, tk.ID, sent.ID, false)
	mustCode(t, err, errs.Forbidden)
	_, err = e.svc.MyAttachment(uctx, tk.ID, pending.ID, false)
	mustCode(t, err, errs.NotFound)
	_, err = e.svc.AdminAttachment(actx, otherTk.ID, sent.ID, false)
	mustCode(t, err, errs.NotFound)

	if err := e.svc.UserClose(uctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	// 已解决只是状态，图保留到满 7 天，期间仍能下载
	if _, err = e.svc.MyAttachment(uctx, tk.ID, sent.ID, false); err != nil {
		t.Fatalf("已解决的单本人仍应能看图：%v", err)
	}
	if _, err = e.svc.AdminAttachment(actx, tk.ID, sent.ID, false); err != nil {
		t.Fatalf("已解决的单后台仍应能看图：%v", err)
	}
}

// 客服发图：公开回复的图用户看得到、下得到；客服的图不占用户这一轮的额度。
func TestPGAttachmentAgentImages(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	tk := newTicket(t, e, uctx)

	_, err := e.svc.AdminUploadAttachment(uctx, tk.ID, ImageUpload{Data: testJPEG(t)})
	mustCode(t, err, errs.Forbidden)

	pub, err := e.svc.AdminUploadAttachment(actx, tk.ID, ImageUpload{Data: testJPEG(t)})
	if err != nil {
		t.Fatal(err)
	}
	// 客服的图不能被用户拿去挂，用户的回复也挂不走
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "x", []uuid.UUID{pub.ID}, nil), errs.ValidationFailed)
	// 没图又没字仍拒
	mustCode(t, e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: " "}), errs.ValidationFailed)

	// 客服传了图但没发出，不占用户这一轮：用户仍能传满 10 张
	for i := 0; i < RoundImageLimit; i++ {
		mustUpload(t, e.svc, uctx, &tk.ID, testJPEG(t))
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "", AttachmentIDs: []uuid.UUID{pub.ID}}); err != nil {
		t.Fatal(err)
	}
	// 已发出的不能再挂一次
	mustCode(t, e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "x", AttachmentIDs: []uuid.UUID{pub.ID}}), errs.ValidationFailed)

	d, err := e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	var seen []uuid.UUID
	for _, m := range d.Messages {
		for _, a := range m.Attachments {
			seen = append(seen, a.ID)
		}
	}
	if len(seen) != 1 || seen[0] != pub.ID {
		t.Fatalf("用户端只该看到公开回复的那张：%v", seen)
	}
	if _, err := e.svc.MyAttachment(uctx, tk.ID, pub.ID, false); err != nil {
		t.Fatalf("用户应能下载客服公开发的图：%v", err)
	}

	ad, err := e.svc.AdminTicket(actx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range ad.Messages {
		n += len(m.Attachments)
	}
	if n != 1 {
		t.Fatalf("后台应看到一张，得 %d", n)
	}

	attBefore := e.countAtt(t, ctx, "ticket_id = ?", tk.ID)
	if err := e.svc.UserClose(uctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	// 已解决只是状态：图保留到已解决满 7 天，期间客服照样能传（随后发回复会重新打开）
	if _, err = e.svc.AdminUploadAttachment(actx, tk.ID, ImageUpload{Data: testJPEG(t)}); err != nil {
		t.Fatalf("已解决的工单客服仍可传图：%v", err)
	}
	if e.countAtt(t, ctx, "ticket_id = ?", tk.ID) != attBefore+1 {
		t.Fatal("关单不再立刻删图")
	}
}

// 每轮 10 张：客服公开回复后清零；累计 50 张封顶；建单前暂存 10 张。
func TestPGAttachmentLimits(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	tk := newTicket(t, e, uctx)
	img := testJPEG(t)

	for round := 0; round < TicketImageLimit/RoundImageLimit; round++ {
		for i := 0; i < RoundImageLimit; i++ {
			u := mustUpload(t, e.svc, uctx, &tk.ID, img)
			want := min(RoundImageLimit-i, TicketImageLimit-round*RoundImageLimit-i) - 1
			if u.Remaining != want {
				t.Fatalf("第 %d 轮第 %d 张 remaining=%d，期望 %d", round, i, u.Remaining, want)
			}
		}
		_, err := e.svc.UploadAttachment(uctx, &tk.ID, ImageUpload{Data: img})
		if !errors.Is(err, ErrImageRoundLimit) {
			t.Fatalf("第 %d 轮第 11 张应拒，得 %v", round, err)
		}
		if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "请继续"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.UploadAttachment(uctx, &tk.ID, ImageUpload{Data: img}); !errors.Is(err, ErrImageTicketLimit) {
		t.Fatalf("累计 %d 张后应拒，得 %v", TicketImageLimit, err)
	}
	if n := e.countAtt(t, ctx, "ticket_id = ?", tk.ID); n != TicketImageLimit {
		t.Fatalf("应存 %d 张，得 %d", TicketImageLimit, n)
	}

	for i := 0; i < StagedImageLimit; i++ {
		mustUpload(t, e.svc, uctx, nil, img)
	}
	if _, err := e.svc.UploadAttachment(uctx, nil, ImageUpload{Data: img}); !errors.Is(err, ErrImageStagedLimit) {
		t.Fatalf("暂存第 11 张应拒，得 %v", err)
	}
}

// 解压炸弹、伪装文件、超体积：在解码前拒，不落库。
func TestPGAttachmentRejectsBadFiles(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)
	tk := newTicket(t, e, uctx)

	// 炸弹没有像素数据：只读文件头就按尺寸拒
	tooBig, badFormat := "图片尺寸太大", "只支持 JPG、PNG、WebP 图片"
	for name, c := range map[string]struct {
		raw  []byte
		want string
	}{
		"bomb-30000": {bombPNG(30000, 30000), tooBig},
		"bomb-49MP":  {bombPNG(7000, 7000), tooBig},
		"gif":        {[]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"), badFormat},
		"svg":        {[]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`), badFormat},
	} {
		_, err := e.svc.UploadAttachment(uctx, &tk.ID, ImageUpload{Data: c.raw})
		mustCode(t, err, errs.ValidationFailed)
		if got := errs.As(err).Fields["file"]; got != c.want {
			t.Fatalf("%s：file 字段 %q，期望 %q", name, got, c.want)
		}
	}
	_, err := e.svc.UploadAttachment(uctx, &tk.ID, ImageUpload{Data: make([]byte, imagesafe.MaxBytes+1)})
	mustCode(t, err, errs.PayloadTooLarge)
	if n := e.countAtt(t, ctx, "user_id = ?", user); n != 0 {
		t.Fatalf("被拒的不该落库：%d", n)
	}
}

// 四条关单路径（用户关、撤回、客服关、3 天自动）都只是标为已解决，图都保留；删图只靠已解决满 7 天的对账。
func TestPGAttachmentKeptOnEveryClosePath(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	img := testJPEG(t)

	withImages := func() Ticket {
		tk := newTicket(t, e, uctx)
		u := mustUpload(t, e.svc, uctx, &tk.ID, img)
		if err := e.svc.UserReply(uctx, tk.ID, "图", []uuid.UUID{u.ID}, nil); err != nil {
			t.Fatal(err)
		}
		mustUpload(t, e.svc, uctx, &tk.ID, img) // 还没发出的也删
		return tk
	}
	staged := mustUpload(t, e.svc, uctx, nil, img)

	closers := map[string]func(Ticket){
		"user_close": func(tk Ticket) {
			if err := e.svc.UserClose(uctx, tk.ID, nil); err != nil {
				t.Fatal(err)
			}
		},
		"withdraw": func(tk Ticket) {
			if err := e.svc.Withdraw(uctx, tk.ID, ""); err != nil {
				t.Fatal(err)
			}
		},
		"agent_close": func(tk Ticket) {
			if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusResolved}); err != nil {
				t.Fatal(err)
			}
		},
		"auto_close": func(tk Ticket) {
			if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "请提供截图"}); err != nil {
				t.Fatal(err)
			}
			if err := e.exec(ctx, `UPDATE tickets SET updated_at = now() - interval '73 hours' WHERE id = ?`, tk.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.AutoCloseScheduled(reqmeta.With(ctx, reqmeta.Meta{})); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, closeIt := range closers {
		tk := withImages()
		if e.countAtt(t, ctx, "ticket_id = ?", tk.ID) != 2 {
			t.Fatalf("%s：关之前应有 2 张", name)
		}
		closeIt(tk)
		var st string
		if err := e.row(ctx, `SELECT status FROM tickets WHERE id = ?`, tk.ID).Scan(&st); err != nil || st != StatusResolved {
			t.Fatalf("%s：应已解决，得 %s %v", name, st, err)
		}
		if n := e.countAtt(t, ctx, "ticket_id = ?", tk.ID); n != 2 {
			t.Fatalf("%s：关单不再删图，应剩 2 张，得 %d", name, n)
		}
		if n := e.countBlobsOf(t, ctx, tk.ID); n != 0 {
			t.Fatalf("%s：字节表有 %d 行没有对应附件", name, n)
		}
	}

	if e.countAtt(t, ctx, "id = ?", staged.ID) != 1 {
		t.Fatal("别的暂存附件不该被删")
	}
}

// 对账：过期没发出的、已注销用户的、已解决满 7 天的；字节表超线告警。
func TestPGAttachmentSweep(t *testing.T) {
	e, ctx := newEnv(t)
	alerts := &fakeAttachmentAlerts{}
	e.svc.UseAttachmentAlerts(alerts)
	user, gone := e.mkUser(t, ctx, nil), e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, gctx, actx := asUser(ctx, user), asUser(ctx, gone), e.asAdmin(ctx, admin)
	img := testJPEG(t)

	oldPending := mustUpload(t, e.svc, uctx, nil, img)
	freshPending := mustUpload(t, e.svc, uctx, nil, img)
	if err := e.exec(ctx, `UPDATE ticket_attachments SET created_at = now() - interval '2 hours' WHERE id = ?`, oldPending.ID); err != nil {
		t.Fatal(err)
	}
	goneAtt := mustUpload(t, e.svc, gctx, nil, img)
	e.users.mu.Lock()
	e.users.deleted = []uuid.UUID{gone}
	e.users.mu.Unlock()

	resolved := newTicket(t, e, uctx)
	mustUpload(t, e.svc, uctx, &resolved.ID, img)
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: resolved.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE tickets SET resolved_at = now() - interval '30 days' WHERE id = ?`, resolved.ID); err != nil {
		t.Fatal(err)
	}

	e.svc.alertBytes = 1
	r, err := e.svc.SweepAttachments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.Pending < 1 || r.DeletedUsers < 1 || r.Resolved < 1 || r.BlobBytes <= 0 {
		t.Fatalf("对账结果 %+v", r)
	}
	if len(alerts.got) != 1 || alerts.got[0] != r.BlobBytes {
		t.Fatalf("超线应告警一次：%v", alerts.got)
	}
	for name, c := range map[string]int{
		"old_pending":  e.countAtt(t, ctx, "id = ?", oldPending.ID),
		"deleted_user": e.countAtt(t, ctx, "id = ?", goneAtt.ID),
		"resolved_30d": e.countAtt(t, ctx, "ticket_id = ?", resolved.ID),
	} {
		if c != 0 {
			t.Fatalf("%s 应被删", name)
		}
	}
	if e.countAtt(t, ctx, "id = ?", freshPending.ID) != 1 {
		t.Fatal("没过期的暂存不该删")
	}
	// 幂等：再跑一轮不报错、不多删
	before := e.countAtt(t, ctx, "user_id IN (?, ?)", user, gone)
	if _, err := e.svc.SweepAttachments(ctx); err != nil {
		t.Fatal(err)
	}
	if after := e.countAtt(t, ctx, "user_id IN (?, ?)", user, gone); after != before {
		t.Fatalf("第二轮不该再删：%d → %d", before, after)
	}
}

// 已解决满 7 天删图：第 6 天不删、第 7 天删；期间用户回复重开不删；重开后再解决从头计时。
func TestPGAttachmentResolvedTTL(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	img := testJPEG(t)
	if ResolvedAttachmentTTL != 7*24*time.Hour {
		t.Fatalf("保留期应为 7 天：%v", ResolvedAttachmentTTL)
	}

	resolvedAgo := func(ago string) Ticket {
		tk := newTicket(t, e, uctx)
		u := mustUpload(t, e.svc, uctx, &tk.ID, img)
		if err := e.svc.UserReply(uctx, tk.ID, "图", []uuid.UUID{u.ID}, nil); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusResolved}); err != nil {
			t.Fatal(err)
		}
		if err := e.exec(ctx, `UPDATE tickets SET resolved_at = now() - ?::interval WHERE id = ?`, ago, tk.ID); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	day6 := resolvedAgo("6 days 23 hours")
	day7 := resolvedAgo("7 days 1 minute")
	// 第 8 天以前被用户回复重开了：不再是已解决，不删
	reopened := resolvedAgo("8 days")
	if err := e.svc.UserReply(uctx, reopened.ID, "还是不行", nil, nil); err != nil {
		t.Fatal(err)
	}
	// 重开后再解决：从再解决的时刻起算，旧的 resolved_at 不能沿用
	again := resolvedAgo("10 days")
	if err := e.svc.UserReply(uctx, again.ID, "又坏了", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: again.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.SweepAttachments(ctx); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		tk   Ticket
		want int
	}{"day6": {day6, 1}, "day7": {day7, 0}, "reopened": {reopened, 1}, "re-resolved": {again, 1}} {
		if n := e.countAtt(t, ctx, "ticket_id = ?", c.tk.ID); n != c.want {
			t.Fatalf("%s：剩 %d 张，期望 %d", name, n, c.want)
		}
	}

	// 再解决之后满 7 天才删
	if err := e.exec(ctx, `UPDATE tickets SET resolved_at = now() - interval '7 days 1 minute' WHERE id = ?`, again.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SweepAttachments(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.countAtt(t, ctx, "ticket_id = ?", again.ID); n != 0 {
		t.Fatalf("再解决满 7 天应删，剩 %d", n)
	}
}

// 彻底删除用户（purge_user_data）连附件一起清，别人的不动。
func TestPGAttachmentPurgeUser(t *testing.T) {
	e, ctx := newEnv(t)
	user, other := e.mkUser(t, ctx, nil), e.mkUser(t, ctx, nil)
	uctx, octx := asUser(ctx, user), asUser(ctx, other)
	img := testJPEG(t)
	tk := newTicket(t, e, uctx)
	mustUpload(t, e.svc, uctx, &tk.ID, img)
	mustUpload(t, e.svc, uctx, nil, img)
	keep := mustUpload(t, e.svc, octx, nil, img)

	if err := e.exec(ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, user); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `SELECT purge_user_data(?)`, user); err != nil {
		t.Fatal(err)
	}
	if n := e.countAtt(t, ctx, "user_id = ? OR ticket_id = ?", user, tk.ID); n != 0 {
		t.Fatalf("purge 后应无附件，剩 %d", n)
	}
	if n := e.countBlobsOf(t, ctx, tk.ID); n != 0 {
		t.Fatalf("字节表有 %d 行孤儿", n)
	}
	if e.countAtt(t, ctx, "id = ?", keep.ID) != 1 {
		t.Fatal("别人的附件不该动")
	}
}

// 并发：20 路同时往同一张工单上传，恰好 10 张成功（锁工单行再数）。真提交，不包测试事务。
func TestPGAttachmentConcurrentRoundLimit(t *testing.T) {
	e, ctx := newCommittedEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)
	tk := newTicket(t, e, uctx)
	t.Cleanup(func() { _ = e.svc.UserClose(asUser(context.Background(), user), tk.ID, nil) })
	img := testJPEG(t)

	const n = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited, other := 0, 0, []error{}
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := e.svc.UploadAttachment(asUser(ctx, user), &tk.ID, ImageUpload{Data: img})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrImageRoundLimit):
				limited++
			default:
				other = append(other, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(other) > 0 {
		t.Fatalf("意外错误：%v", other)
	}
	stored := e.countAtt(t, ctx, "ticket_id = ?", tk.ID)
	if ok != RoundImageLimit || limited != n-RoundImageLimit || stored != RoundImageLimit {
		t.Fatalf("成功 %d、超限 %d、落库 %d，期望 %d/%d/%d", ok, limited, stored, RoundImageLimit, n-RoundImageLimit, RoundImageLimit)
	}
}
