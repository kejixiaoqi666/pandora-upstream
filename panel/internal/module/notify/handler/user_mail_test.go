package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/google/uuid"
)

// SendUserMail 记下输入。
func (f *fakeNotify) SendUserMail(_ context.Context, in service.UserMailInput) error {
	f.userMailIn = append(f.userMailIn, in)
	return nil
}

func TestSendUserMail(t *testing.T) {
	fake := &fakeNotify{}
	e, k := setupEngine(fake)
	id := uuid.MustParse("22222222-2222-4222-8222-222222222222")

	w := doNotify(e, http.MethodPost, "/v1/users/"+id.String()+"/mail", `{"subject":"申请已通过","body":"你好"}`)
	if w.Code != http.StatusOK || w.Body.String() != `{"queued":true}` {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if k.authCalls != 1 || len(k.idemScopes) != 1 || k.idemScopes[0] != "user_mail" {
		t.Fatalf("中间件 auth=%d idem=%v", k.authCalls, k.idemScopes)
	}
	if len(fake.userMailIn) != 1 || fake.userMailIn[0].UserID != id || fake.userMailIn[0].Subject != "申请已通过" || fake.userMailIn[0].Body != "你好" {
		t.Fatalf("输入 %+v", fake.userMailIn)
	}

	if w = doNotify(e, http.MethodPost, "/v1/users/not-a-uuid/mail", `{"subject":"s","body":"b"}`); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id status %d", w.Code)
	}
	if w = doNotify(e, http.MethodPost, "/v1/users/"+id.String()+"/mail", `{"subject":"s","body":"b","x":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 status %d", w.Code)
	}
	if len(fake.userMailIn) != 1 {
		t.Fatalf("失败不应调到 service，调用 %d 次", len(fake.userMailIn))
	}
}
