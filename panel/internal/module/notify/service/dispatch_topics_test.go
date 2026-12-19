package service

import (
	"context"
	"errors"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/shopspring/decimal"
)

// 四类管理员模板各进各的话题；其余模板（含发给用户的）不带话题。
func TestAdminTopic(t *testing.T) {
	ex := settingssvc.TelegramExtras{AdminTopicPaid: 11, AdminTopicTicket: 22, AdminTopicAlert: 33, AdminTopicDaily: 44}
	cases := map[string]int64{
		TemplateAdminOrderPaid:      11,
		TemplateAdminLateApplied:    11,
		TemplateAdminLateHeld:       11,
		TemplateAdminTicketOpened:   22,
		TemplateAdminTicketReplied:  22,
		TemplateAdminIntegrityAlert: 33,
		TemplateAdminDefenseAlert:   33,
		codeAdminDailyReport:        44,
		"order.paid":                0,
	}
	for code, want := range cases {
		if got := adminTopic(code, ex); got != want {
			t.Errorf("%s: 话题 %d，应为 %d", code, got, want)
		}
	}
}

func TestSendTelegramRouted(t *testing.T) {
	ctx := context.Background()
	ex := settingssvc.TelegramExtras{AdminTopicPaid: 7}

	t.Run("群组管理员模板带话题", func(t *testing.T) {
		fake := &fakeTG{}
		s := &Service{settings: &fakeSettings{tgx: ex}, tg: fake}
		if _, err := s.sendTelegramRouted(ctx, "t", -100, TemplateAdminOrderPaid, "x"); err != nil {
			t.Fatal(err)
		}
		if len(fake.sent) != 1 || fake.sent[0].Thread != 7 {
			t.Fatalf("sent %+v", fake.sent)
		}
	})
	t.Run("私聊与用户模板不带话题", func(t *testing.T) {
		fake := &fakeTG{}
		s := &Service{settings: &fakeSettings{tgx: ex}, tg: fake}
		_, _ = s.sendTelegramRouted(ctx, "t", 100, TemplateAdminOrderPaid, "x")
		_, _ = s.sendTelegramRouted(ctx, "t", -100, "order.paid", "x")
		if len(fake.sent) != 2 || fake.sent[0].Thread != 0 || fake.sent[1].Thread != 0 {
			t.Fatalf("sent %+v", fake.sent)
		}
	})
	t.Run("话题不存在退回群主线", func(t *testing.T) {
		fake := &fakeTG{threadErr: &TelegramError{Status: 400, Detail: "HTTP 400 Bad Request: message thread not found"}}
		s := &Service{settings: &fakeSettings{tgx: ex}, tg: fake}
		if _, err := s.sendTelegramRouted(ctx, "t", -100, TemplateAdminOrderPaid, "x"); err != nil {
			t.Fatal(err)
		}
		if len(fake.sent) != 2 || fake.sent[0].Thread != 7 || fake.sent[1].Thread != 0 {
			t.Fatalf("sent %+v", fake.sent)
		}
	})
	t.Run("别的错误不重发", func(t *testing.T) {
		fake := &fakeTG{threadErr: &TelegramError{Status: 403, Detail: "HTTP 403 Forbidden", Permanent: true}}
		s := &Service{settings: &fakeSettings{tgx: ex}, tg: fake}
		_, err := s.sendTelegramRouted(ctx, "t", -100, TemplateAdminOrderPaid, "x")
		var te *TelegramError
		if !errors.As(err, &te) || len(fake.sent) != 1 {
			t.Fatalf("err %v sent %+v", err, fake.sent)
		}
	})
}

func TestDailyDeltaFormat(t *testing.T) {
	d := decimal.RequireFromString
	cases := []struct{ got, want string }{
		{moneyDelta(d("120"), d("100"), true), "120.00 元（↑ 20.00 元，+20.0%）"},
		{moneyDelta(d("80"), d("100"), true), "80.00 元（↓ 20.00 元，-20.0%）"},
		{moneyDelta(d("50"), d("0"), true), "50.00 元（↑ 50.00 元）"},
		{moneyDelta(d("5"), d("5"), true), "5.00 元（持平）"},
		{moneyDelta(d("8"), d("5"), false), "8.00 元（↑ 3.00 元）"},
		{countDelta(12, 9, " 单"), "12 单（↑ 3）"},
		{countDelta(3, 5, ""), "3（↓ 2）"},
		{countDelta(4, 4, ""), "4（持平）"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("得到 %q，应为 %q", c.got, c.want)
		}
	}
}
