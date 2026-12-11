package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// testCustomLines 走一遍自定义线路：分销商自己改（规整、校验）、后台能看能改能清、暂停时撤下且分销商不能改。
// 由 TestApplyApproveFlow 在分销商刚通过时调用，结束时分销商仍是 active、没有自定义线路。
func testCustomLines(t *testing.T, e *env, uctx, actx context.Context, user uuid.UUID) {
	t.Helper()
	brandLines := func() []string {
		t.Helper()
		b, err := e.svc.Brand(e.ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		return b.CustomLines
	}
	adminLines := func() []string {
		t.Helper()
		page, err := e.svc.AdminResellers(actx, "", 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			if it.UserID == user {
				return it.CustomLines
			}
		}
		t.Fatal("后台列表里没有这位分销商")
		return nil
	}

	// 去掉首尾空白、丢掉空行，顺序不变
	if err := e.svc.SetCustomLines(uctx, []string{"  官网 site.example.test ", "", "TG 群 @demo_group"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"官网 site.example.test", "TG 群 @demo_group"}
	if got := brandLines(); !slices.Equal(got, want) {
		t.Fatalf("拉取端口拿到 %q want %q", got, want)
	}
	if me, _ := e.svc.MyReseller(uctx); !slices.Equal(me.CustomLines, want) {
		t.Fatalf("分销中心总览 %q", me.CustomLines)
	}
	if got := adminLines(); !slices.Equal(got, want) {
		t.Fatalf("后台列表 %q", got)
	}

	// 超条数、超长（31 字）、重复、控制字符都拒，库里不变；30 字整的收
	for name, bad := range map[string][]string{
		"4 条":  {"a", "b", "c", "d"},
		"31 字": {strings.Repeat("官", 31)},
		"重复":   {"官网", " 官网"},
		"控制字符": {"官网\n第二行"},
	} {
		if err := e.svc.SetCustomLines(uctx, bad); err == nil {
			t.Fatalf("%s 应拒绝", name)
		}
	}
	if got := brandLines(); !slices.Equal(got, want) {
		t.Fatalf("被拒后不该改动: %q", got)
	}
	if err := e.svc.SetCustomLines(uctx, []string{strings.Repeat("官", 30), "b", "c"}); err != nil {
		t.Fatalf("3 条、30 字应能存: %v", err)
	}

	// 后台改：同一套校验；改完拉取端口立即看到
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{CustomLines: &[]string{"a", "b", "c", "d"}}); err == nil {
		t.Fatal("后台超条数也应拒绝")
	}
	adminSet := []string{"官网 admin.example.test"}
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{CustomLines: &adminSet}); err != nil {
		t.Fatal(err)
	}
	if got := brandLines(); !slices.Equal(got, adminSet) {
		t.Fatalf("后台改后 %q", got)
	}

	// 暂停：拉取端口不再给自定义线路（品牌名照给），分销商不能改，后台仍能看、能改
	suspended := StatusSuspended
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Status: &suspended}); err != nil {
		t.Fatal(err)
	}
	if b, _ := e.svc.Brand(e.ctx, user); len(b.CustomLines) != 0 || b.Name == "" {
		t.Fatalf("暂停后应撤下自定义线路、保留品牌名: %+v", b)
	}
	if err := e.svc.SetCustomLines(uctx, []string{"x"}); !errors.Is(err, errSuspended) {
		t.Fatalf("暂停中分销商改应 403，got %v", err)
	}
	if got := adminLines(); !slices.Equal(got, adminSet) {
		t.Fatalf("暂停中后台仍应看到 %q", got)
	}
	active := StatusActive
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Status: &active}); err != nil {
		t.Fatal(err)
	}
	if got := brandLines(); !slices.Equal(got, adminSet) {
		t.Fatalf("恢复后应重新显示 %q", got)
	}

	// 后台清空
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{CustomLines: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	if got := brandLines(); len(got) != 0 {
		t.Fatalf("后台清空后 %q", got)
	}
	if got := adminLines(); len(got) != 0 {
		t.Fatalf("后台清空后列表 %q", got)
	}
}
