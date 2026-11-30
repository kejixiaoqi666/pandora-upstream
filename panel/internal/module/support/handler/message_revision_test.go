package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/service"
)

type messageService struct {
	fakeSvc
	edit            func(service.MessageMutationInput) error
	withdrawMessage func(service.MessageWithdrawInput) error
}

func (s *messageService) EditMessage(_ context.Context, in service.MessageMutationInput) error {
	return s.edit(in)
}
func (s *messageService) WithdrawMessage(_ context.Context, in service.MessageWithdrawInput) error {
	return s.withdrawMessage(in)
}

func TestMessageRoutes(t *testing.T) {
	tid, mid := uuid.New(), uuid.New()
	path := "/v1/tickets/" + tid.String() + "/messages/" + mid.String()
	called := 0
	svc := &messageService{
		edit: func(in service.MessageMutationInput) error {
			called++
			if in.TicketID != tid || in.MessageID != mid || in.Body != "修改消息" || in.Version != 2 || in.Reply == nil {
				t.Fatalf("编辑绑定错误: %+v", in)
			}
			return nil
		},
		withdrawMessage: func(in service.MessageWithdrawInput) error {
			called++
			if in.TicketID != tid || in.MessageID != mid || in.Version != 3 || in.Reply == nil {
				t.Fatalf("撤回绑定错误: %+v", in)
			}
			return nil
		},
	}
	rec := &kitRec{}
	e := newEngine(svc, true, rec)
	mustStatus(t, do(e, http.MethodPatch, path, `{"body":"修改消息","version":2}`), http.StatusOK)
	mustStatus(t, do(e, http.MethodPost, path+"/withdraw", `{"version":3}`), http.StatusOK)
	mustStatus(t, do(e, http.MethodPatch, path, `{"body":"x","version":2,"internal_note":true}`), http.StatusBadRequest)
	mustStatus(t, do(e, http.MethodPatch, "/v1/tickets/"+tid.String()+"/messages/bad", `{}`), http.StatusNotFound)
	if called != 2 {
		t.Fatalf("调用次数 %d", called)
	}
	// 用户端根本不注册这两条路由。
	mustStatus(t, do(newEngine(svc, false, nil), http.MethodPatch, path, `{}`), http.StatusNotFound)
}
