package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/settings/model"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 切换开关后只推管理端一条 switches.changed，载荷是开关代码与新状态。
func TestSetSwitchPublishesToAdmin(t *testing.T) {
	st := &fakeStore{rows: map[string]model.FeatureSwitch{
		"billing.checkout": {Code: "billing.checkout", Enabled: true},
	}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	pub, spy := newRTSpy(t, realtime.ChannelAdmin(), realtime.ChannelPublic())
	s.UseRealtime(pub)

	if err := s.SetSwitch(context.Background(), "billing.checkout", false, "维护"); err != nil {
		t.Fatal(err)
	}
	spy.expect(t, realtime.ChannelAdmin(), realtime.TopicSwitches, map[string]any{
		"code":    "billing.checkout",
		"enabled": false,
	})
	spy.expectNoneOn(t, realtime.ChannelPublic(), 200*time.Millisecond)
}

// 被规则拒绝的切换不推。
func TestSetSwitchRejectedDoesNotPublish(t *testing.T) {
	st := &fakeStore{rows: map[string]model.FeatureSwitch{
		"billing.checkout": {Code: "billing.checkout", Enabled: true},
	}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	pub, spy := newRTSpy(t, realtime.ChannelAdmin(), realtime.ChannelPublic())
	s.UseRealtime(pub)

	if err := s.SetSwitch(context.Background(), "billing.checkout", false, "  "); err == nil {
		t.Fatal("不填原因的关闭不该成功")
	}
	spy.expectNone(t, 200*time.Millisecond)
}

type switchEvents struct{ got []string }

func (s *switchEvents) SwitchChanged(_ context.Context, code string, enabled bool) {
	s.got = append(s.got, fmt.Sprintf("%s=%v", code, enabled))
}

// 开关值真的变了才通知监听方（节点会话据此重新协商访问留证）；写回同一个值、被拒绝的切换都不通知。
func TestSetSwitchNotifiesListenerOnlyOnChange(t *testing.T) {
	st := &fakeStore{rows: map[string]model.FeatureSwitch{
		SwitchSecurityAccessEvidence: {Code: SwitchSecurityAccessEvidence, Enabled: false},
	}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	ln := &switchEvents{}
	s.UseSwitchChangeListener(ln)
	ctx := context.Background()
	if err := s.SetSwitch(ctx, SwitchSecurityAccessEvidence, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSwitch(ctx, SwitchSecurityAccessEvidence, true, "再存一次"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSwitch(ctx, SwitchSecurityAccessEvidence, false, "  "); err == nil {
		t.Fatal("不填原因的关闭不该成功")
	}
	if err := s.SetSwitch(ctx, SwitchSecurityAccessEvidence, false, "查完了"); err != nil {
		t.Fatal(err)
	}
	want := []string{SwitchSecurityAccessEvidence + "=true", SwitchSecurityAccessEvidence + "=false"}
	if !slices.Equal(ln.got, want) {
		t.Fatalf("通知 %v，要 %v", ln.got, want)
	}
}
