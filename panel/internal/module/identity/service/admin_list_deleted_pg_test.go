package service

import (
	"testing"

	"github.com/google/uuid"
)

// 后台用户列表不选状态时不含已注销（11-12 体检：3,699 人里 373 个是注销后的空壳）；
// 选「已注销」、按 id 精确查照常能看到；与批量运营的缺省同一批人。
func TestPGListUsersDefaultExcludesDeleted(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)
	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	// 真实注销会把邮箱换成占位值；这里只改状态，保留邮箱好按 tag 圈出这两个人
	if err := e.exec(ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, b.ID); err != nil {
		t.Fatal(err)
	}
	list := func(f UserFilter) string {
		t.Helper()
		rows, total, err := e.svc.ListUsers(actx, f, UserSort{}, 50, 0)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		if total != int64(len(rows)) {
			t.Fatalf("%+v: total %d 与行数 %d 不一致", f, total, len(rows))
		}
		return idSet(rows)
	}
	if got := list(UserFilter{Query: tag}); got != wantSet(a) {
		t.Fatalf("不选状态应不含已注销：%s，期望 %s", got, wantSet(a))
	}
	if got := list(UserFilter{Query: tag, Statuses: []string{StatusDeleted}}); got != wantSet(b) {
		t.Fatalf("选已注销应只有注销的：%s", got)
	}
	if got := list(UserFilter{Query: b.ID.String()}); got != wantSet(b) {
		t.Fatalf("按 id 精确查应能看到已注销：%s", got)
	}
	// 按注册时间以外的键排序走另一条路径（先取全部命中 id），口径要一样
	rows, total, err := e.svc.ListUsers(actx, UserFilter{Query: tag}, UserSort{Key: SortBalance}, 50, 0)
	if err != nil || total != 1 || idSet(rows) != wantSet(a) {
		t.Fatalf("按余额排序也应不含已注销：total=%d rows=%s err=%v", total, idSet(rows), err)
	}
}

// 搜索框贴订阅令牌或整条链接能找到主人（含已注销的，用户拿旧链接来问）；
// 认不出的令牌、像令牌的短串不误命中；邮箱搜索不去问 subscription；导出审计不记令牌原文。
func TestPGListUsersBySubToken(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)
	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	if err := e.exec(ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, b.ID); err != nil {
		t.Fatal(err)
	}
	const tokA = "Tok3nAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	const linkB = "https://sub.example.test/a1b2c3d4e5f6/Tok3nBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	fs.tokenOwners = map[string]uuid.UUID{tokA: a.ID, linkB: b.ID}

	list := func(q string) string {
		t.Helper()
		rows, total, err := e.svc.ListUsers(actx, UserFilter{Query: q}, UserSort{}, 50, 0)
		if err != nil || total != int64(len(rows)) {
			t.Fatalf("%q: total=%d rows=%d err=%v", q, total, len(rows), err)
		}
		return idSet(rows)
	}
	if got := list(tokA); got != wantSet(a) {
		t.Fatalf("贴令牌：%s，期望 %s", got, wantSet(a))
	}
	if got := list(linkB); got != wantSet(b) {
		t.Fatalf("贴已注销用户的链接：%s，期望 %s", got, wantSet(b))
	}
	if got := list(tokA[:len(tokA)-1]); got != "" {
		t.Fatalf("认不出的令牌不该命中：%s", got)
	}
	fs.tokenCalls = nil
	list(tag)
	list(a.Email)
	list(a.ID.String())
	if len(fs.tokenCalls) != 0 {
		t.Fatalf("邮箱、tag、id 不该去按令牌查：%q", fs.tokenCalls)
	}
	// 审计摘要不记令牌原文
	d := UserFilterDigest(UserFilter{Query: " " + linkB + " "})
	if d["q"] != "https://sub.example.test/a1b2c3d4e5f6/"+redactedMark {
		t.Fatalf("审计摘要 q=%v", d["q"])
	}
	if d := UserFilterDigest(UserFilter{Query: a.Email}); d["q"] != a.Email {
		t.Fatalf("邮箱照常记：%v", d["q"])
	}
}
