package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func TestSendUserMailValidation(t *testing.T) {
	svc, _, _ := newUnit(t, &fakeSettings{})
	cases := []UserMailInput{
		{Subject: "  ", Body: ""},
		{Subject: strings.Repeat("主", 201), Body: strings.Repeat("正", 20001)},
		{Subject: "a\nb", Body: "c\x00d"},
	}
	for i, in := range cases {
		f := fieldsOf(t, svc.SendUserMail(context.Background(), in))
		if f["subject"] == "" || f["body"] == "" {
			t.Fatalf("case %d fields %v", i, f)
		}
	}
}

func TestSendUserMailPG(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	u := e.insertTestUser(t, dir)
	// 关掉营销邮件的用户也要收到：这是管理员对他说的具体事，不是营销。
	if err := e.scan(e.ctx, &struct{ UserID uuid.UUID }{}, `INSERT INTO notification_preferences (user_id, category, channel, enabled)
		VALUES (?, 'marketing', 'email', false) RETURNING user_id`, u); err != nil {
		t.Fatal(err)
	}

	if err := e.svc.SendUserMail(e.ctx, UserMailInput{UserID: u, Subject: " 申请已通过 ", Body: "你好"}); err != nil {
		t.Fatal(err)
	}
	rows := e.rows(t)
	if len(rows) != 1 || rows[0].TemplateCode != TemplateBroadcast || rows[0].Status != "queued" || !rows[0].HasPayload {
		t.Fatalf("投递 %+v", rows)
	}
	ds, err := e.repo.ClaimDeliveries(e.ctx, ChannelEmail, 10, time.Minute, nil, nil)
	if err != nil || len(ds) != 1 || ds[0].UserID == nil || *ds[0].UserID != u {
		t.Fatalf("claim %v %v", ds, err)
	}
	raw, err := e.svc.sealer.Open(ds[0].PayloadEnc, deliveryAAD(ds[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	var p deliveryPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.Vars["subject"] != "申请已通过" || p.Vars["body"] != "你好" {
		t.Fatalf("载荷 %+v", p.Vars)
	}

	var n int
	for _, ev := range e.audit.events {
		if ev.Action == "user.mail_sent" {
			n++
			if ev.ResourceID == nil || *ev.ResourceID != u || ev.Data["subject_len"] != 5 {
				t.Fatalf("审计 %+v", ev)
			}
		}
	}
	if n != 1 {
		t.Fatalf("审计 %d 条", n)
	}

	err = e.svc.SendUserMail(e.ctx, UserMailInput{UserID: uuid.New(), Subject: "s", Body: "b"})
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.NotFound {
		t.Fatalf("无邮箱应 404：%v", err)
	}
	if len(e.rows(t)) != 1 {
		t.Fatal("失败不应多写投递")
	}
}
