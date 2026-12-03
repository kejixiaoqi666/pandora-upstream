package service

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

type fakeMarks struct{ owners map[string]MarkRef }

func (f fakeMarks) MarkOwners(_ context.Context, text string) ([]MarkRef, error) {
	var out []MarkRef
	for m, r := range f.owners {
		if contains(text, m) {
			out = append(out, r)
		}
	}
	return out, nil
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestTraceMarkAndWatermarkSwitch(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("leaker@example.test")

	if _, err := e.svc.TraceMark(e.ctx, "x"); !isCode(err, errs.Unavailable) {
		t.Fatalf("没接订阅模块应 503：%v", err)
	}
	e.svc.UseMarkTracer(fakeMarks{owners: map[string]MarkRef{"pdwm-aaaaaaaaaaaaaaaa": {Mark: "pdwm-aaaaaaaaaaaaaaaa", UserID: u, CredentialID: uuid.New()}}})
	if _, err := e.svc.TraceMark(e.ctx, "  "); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("空内容应报校验错误：%v", err)
	}
	hits, err := e.svc.TraceMark(e.ctx, "# pdwm-aaaaaaaaaaaaaaaa\nproxies:")
	if err != nil || len(hits) != 1 || hits[0].UserID != u || hits[0].Email != "leaker@example.test" {
		t.Fatalf("溯源：%+v %v", hits, err)
	}
	if hits, err := e.svc.TraceMark(e.ctx, "没有标记"); err != nil || len(hits) != 0 {
		t.Fatalf("无标记：%+v %v", hits, err)
	}

	if e.svc.WatermarkOn() {
		t.Fatal("缺省应关闭")
	}
	in, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.SubWatermark = true
	if _, err := e.svc.SaveSettings(e.ctx, in, "测试"); err != nil {
		t.Fatalf("保存设置：%v", err)
	}
	if !e.svc.WatermarkOn() {
		t.Fatal("保存后应开启")
	}
}
