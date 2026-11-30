package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestNodeTransportOrderDefault(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	got, err := s.NodeTransportOrder(context.Background())
	if err != nil || !slices.Equal(got, []string{"grpc", "websocket", "https"}) {
		t.Fatalf("缺省：%v %v", got, err)
	}
	// 库里手改成不合规的值：按缺省，不报错
	st.kv[keyNodeTransportOrder] = json.RawMessage(`["grpc"]`)
	if got, err = s.NodeTransportOrder(context.Background()); err != nil || len(got) != 3 {
		t.Fatalf("不合规的库值应按缺省：%v %v", got, err)
	}
}

func TestSetNodeTransportOrder(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newService(st, fakeTx{}, nil, nil, al)
	ctx := context.Background()

	// 规整：大小写与空白
	if err := s.SetNodeTransportOrder(ctx, []string{" WebSocket ", "grpc", "HTTPS"}); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, _ := s.NodeTransportOrder(ctx)
	if !slices.Equal(got, []string{"websocket", "grpc", "https"}) {
		t.Fatalf("got %v", got)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditNodeTransportChanged {
		t.Fatalf("audit %+v", al.entries)
	}
	// 没变不写不审计
	if err := s.SetNodeTransportOrder(ctx, []string{"websocket", "grpc", "https"}); err != nil || len(al.entries) != 1 {
		t.Fatalf("没变不该再审计：%v %d", err, len(al.entries))
	}
	// 校验
	for _, bad := range [][]string{nil, {"grpc"}, {"grpc", "grpc", "https"}, {"grpc", "websocket", "quic"}, {"grpc", "websocket", "https", "grpc"}} {
		err := s.SetNodeTransportOrder(ctx, bad)
		var e *errs.Error
		if !errors.As(err, &e) || e.Fields["transport_order"] == "" {
			t.Fatalf("%v 应 422 fields.transport_order：%v", bad, err)
		}
	}
}
