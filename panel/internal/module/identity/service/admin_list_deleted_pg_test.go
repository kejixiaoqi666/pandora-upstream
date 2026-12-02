package service

import "testing"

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
