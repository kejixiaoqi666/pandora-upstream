package service

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

type wmSwitch struct{ on bool }

func (w *wmSwitch) WatermarkOn() bool { return w.on }

func TestPullWatermarkAndTraceBack(t *testing.T) {
	de, ctx, user, _, token := setupPull(t)
	sw := &wmSwitch{}
	de.svc.UseWatermark(sw)

	// 开关关着：正文里没有标记
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	if got := render.ExtractMarks(string(res.Body)); len(got) != 0 {
		t.Fatalf("开关关着不该有标记：%v", got)
	}

	// 开着：正文带且只带一个标记，重复拉取标记不变，能查回账号
	sw.on = true
	first, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	marks := render.ExtractMarks(string(first.Body))
	if len(marks) != 1 {
		t.Fatalf("应有一个标记：%v\n%s", marks, first.Body)
	}
	again, _ := pull(de, ctx, token, testPrefix)
	if m2 := render.ExtractMarks(string(again.Body)); len(m2) != 1 || m2[0] != marks[0] {
		t.Fatalf("同一份凭据标记应固定：%v vs %v", m2, marks)
	}
	owners, err := de.svc.MarkOwners(ctx, "转贴的内容\n"+string(first.Body)+"\n尾")
	if err != nil || len(owners) != 1 || owners[0].UserID != user || owners[0].Revoked || owners[0].Mark != marks[0] {
		t.Fatalf("查回：%+v %v", owners, err)
	}
	// 没标记、或标记不属于任何凭据：空
	if o, err := de.svc.MarkOwners(ctx, "没有标记"); err != nil || len(o) != 0 {
		t.Fatalf("无标记：%+v %v", o, err)
	}
	if o, err := de.svc.MarkOwners(ctx, "# "+render.MarkFromDigest(make([]byte, 16))); err != nil || len(o) != 0 {
		t.Fatalf("陌生标记：%+v %v", o, err)
	}
	if !strings.Contains(string(first.Body), "proxies") {
		t.Fatalf("加水印不能破坏正文：\n%s", first.Body)
	}
}
