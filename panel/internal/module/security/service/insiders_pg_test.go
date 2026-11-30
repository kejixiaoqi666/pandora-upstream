package service

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func TestNormalizeInsiderValue(t *testing.T) {
	for _, tc := range []struct {
		kind, in, want string
		ok             bool
	}{
		{InsiderEmail, "  Leak.Er@Example.COM ", "leak.er@example.com", true},
		{InsiderEmail, "Name <a@b.com>", "", false},
		{InsiderEmail, "no-at-sign", "", false},
		{InsiderIP, " 203.0.113.7 ", "203.0.113.7", true},
		{InsiderIP, "::ffff:203.0.113.7", "203.0.113.7", true},
		{InsiderIP, "203.0.113.0/24", "", false},
		{"ua", "python", "", false},
	} {
		got, ok := NormalizeInsiderValue(tc.kind, tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("%s %q：得到 %q %v", tc.kind, tc.in, got, ok)
		}
	}
}

// 加名单：规整、去重、已存在跳过、写错的原样回；列表带整张名单的条数。
func TestInsidersAddAndListPG(t *testing.T) {
	e := newPGEnv(t)
	in := AddInsidersInput{Reason: "导入", Entries: []InsiderEntry{
		{InsiderEmail, "A@Example.com", "内鬼账号"},
		{InsiderEmail, "a@example.com", "重复"},
		{InsiderIP, "203.0.113.7", "内鬼IP"},
		{InsiderIP, "203.0.113.0/24", ""},
		{InsiderEmail, "oops", ""},
	}}
	res, err := e.svc.AddInsiders(e.ctx, in)
	if err != nil || res.Added != 2 || res.Existing != 0 || len(res.Invalid) != 2 {
		t.Fatalf("首次：%+v %v", res, err)
	}
	res, err = e.svc.AddInsiders(e.ctx, in)
	if err != nil || res.Added != 0 || res.Existing != 2 {
		t.Fatalf("重复：%+v %v", res, err)
	}
	rows, total, counts, err := e.svc.ListInsiders(e.ctx, InsiderFilter{Kind: InsiderEmail, Limit: 10})
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Value != "a@example.com" || rows[0].Label != "内鬼账号" || counts.Emails != 1 || counts.IPs != 1 {
		t.Fatalf("列表：%+v %d %+v %v", rows, total, counts, err)
	}
	rows, total, _, err = e.svc.ListInsiders(e.ctx, InsiderFilter{Q: "203.0.113", Limit: 10})
	if err != nil || total != 1 || rows[0].Kind != InsiderIP {
		t.Fatalf("搜索：%+v %d %v", rows, total, err)
	}
	if _, err := e.svc.AddInsiders(e.ctx, AddInsidersInput{}); err == nil {
		t.Fatal("空批次应拒绝")
	}
}

// 永不解除：库里拒绝改与删，也不能清空。
func TestInsidersAppendOnlyPG(t *testing.T) {
	e := newPGEnv(t)
	if _, err := e.svc.AddInsiders(e.ctx, AddInsidersInput{Entries: []InsiderEntry{{InsiderEmail, "keep@example.com", ""}}}); err != nil {
		t.Fatal(err)
	}
	conn := testkit.DB(t).Conn(e.ctx)
	for _, sql := range []string{
		"DELETE FROM guard_insiders",
		"UPDATE guard_insiders SET label = 'x'",
		"TRUNCATE guard_insiders",
	} {
		if err := conn.Exec("SAVEPOINT ap").Error; err != nil {
			t.Fatal(err)
		}
		err := conn.Exec(sql).Error
		if err == nil {
			t.Fatalf("%s 应被拒绝", sql)
		}
		if !strings.Contains(err.Error(), "append") && !strings.Contains(err.Error(), "deny") && !strings.Contains(err.Error(), "不允许") && !strings.Contains(err.Error(), "forbidden") {
			t.Logf("%s 被拒：%v", sql, err)
		}
		if err := conn.Exec("ROLLBACK TO SAVEPOINT ap").Error; err != nil {
			t.Fatal(err)
		}
	}
	_, total, _, err := e.svc.ListInsiders(e.ctx, InsiderFilter{Limit: 10})
	if err != nil || total != 1 {
		t.Fatalf("记录应还在：%d %v", total, err)
	}
}
