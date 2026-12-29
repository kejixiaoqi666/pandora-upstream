package service

// 覆盖 00050_user_group_status.sql 与随之而来的行为改动：
//   - DeleteGroup：专属价不再拦删组，没被买过的随组级联删除（审计记 prices_deleted），
//     被礼品卡等引用过的价格让级联撞 RESTRICT 外键，删组回 409；
//   - 价格冻结守卫 catalog_guard_price：组还在时直接 DELETE prices 照旧 23001，只有删组的级联放行；
//   - SetGroupStatus：停用 / 启用、幂等、审计 user_group.status_changed、不存在 404；
//   - AssignGroup：停用组不收新成员（已在组内再提交同组不拦）；
//   - SubmitGeneration / RunGenerationJob：组停用时入队 422、执行时任务失败。

import (
	"errors"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// SetGroupStatus：停用、幂等（重复停用照常成功、各记一条审计）、启用回来、不存在回 404。
func TestPGGroupStatusToggle(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	gid, err := e.svc.CreateGroup(actx, "", "可停用的组", "")
	if err != nil {
		t.Fatal(err)
	}
	statusOf := func() string {
		groups, err := e.svc.AdminListGroups(actx)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if g.ID == gid {
				return g.Status
			}
		}
		t.Fatal("列表里找不到组")
		return ""
	}
	if got := statusOf(); got != GroupActive {
		t.Fatalf("新组 status=%s want active", got)
	}
	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatalf("停用：%v", err)
	}
	if got := statusOf(); got != GroupDisabled {
		t.Fatalf("停用后 status=%s want disabled", got)
	}
	// 幂等：已是停用再停用一次照样成功，审计各记一条
	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatalf("重复停用应幂等：%v", err)
	}
	if e.auditCount(ctx, ActionUserGroupStatusChanged, gid) != 2 {
		t.Fatal("审计应记两条 status_changed")
	}
	if err := e.svc.SetGroupStatus(actx, uuid.New(), true); codeOf(err) != errs.NotFound {
		t.Fatalf("组不存在应 404，得到 %v", err)
	}
	if err := e.svc.SetGroupStatus(actx, gid, false); err != nil {
		t.Fatalf("启用：%v", err)
	}
	if got := statusOf(); got != GroupActive {
		t.Fatalf("启用后 status=%s want active", got)
	}
}

// AssignGroup：停用的组不收新成员（409）；本来就在组里再提交同一个组不算新成员，不报错。
func TestPGAssignDisabledGroup(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	gid, err := e.svc.CreateGroup(actx, "", "停用收人", "")
	if err != nil {
		t.Fatal(err)
	}
	a := e.mkUser(t, ctx, uniqEmail(t, "ugA"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, "ugB"), "Passw0rdLong1")
	if err := e.svc.AssignGroup(actx, a.ID, &gid); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AssignGroup(actx, b.ID, &gid); codeOf(err) != errs.Conflict {
		t.Fatalf("停用组收新成员应 409，得到 %v", err)
	}
	// a 已在组里，再提交同一个组是幂等操作，不拦
	if err := e.svc.AssignGroup(actx, a.ID, &gid); err != nil {
		t.Fatalf("组内成员再提交同组不应报错：%v", err)
	}
	if err := e.svc.AssignGroup(actx, a.ID, nil); err != nil {
		t.Fatalf("移出组：%v", err)
	}
	if err := e.svc.SetGroupStatus(actx, gid, false); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AssignGroup(actx, b.ID, &gid); err != nil {
		t.Fatalf("启用后应能加入：%v", err)
	}
}

// 后台新建用户：邮箱按输入建（大小写归一）、进所选组、普通用户 8 位口令就能登录、审计记 via=admin；
// 同邮箱换大小写再建 409，停用组 422 fields.group_id，什么都不插。
func TestPGAdminCreateUser(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	gid, err := e.svc.CreateGroup(actx, "", "手动开户", "")
	if err != nil {
		t.Fatal(err)
	}
	email := uniqEmail(t, "manual")
	u, err := e.svc.AdminCreateUser(actx, AdminCreateUserInput{
		Email: "  " + strings.ToUpper(email) + " ", Password: "abc12345", GroupID: &gid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != email || u.UserGroupID == nil || *u.UserGroupID != gid || u.Status != StatusActive {
		t.Fatalf("建出的用户 %+v，want email=%s group=%s active", u, email, gid)
	}
	if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, email, "abc12345"); err != nil {
		t.Fatalf("新用户应能用初始口令登录：%v", err)
	}
	var via, group string
	if err := e.row(ctx, `SELECT data->>'via', data->>'group_id' FROM audit_events WHERE action = ? AND resource_id = ?`, ActionCreated, u.ID).Scan(&via, &group); err != nil {
		t.Fatal(err)
	}
	if via != "admin" || group != gid.String() {
		t.Fatalf("审计 via=%q group_id=%q", via, group)
	}

	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatal(err)
	}
	other := uniqEmail(t, "manual-off")
	_, err = e.svc.AdminCreateUser(actx, AdminCreateUserInput{Email: other, Password: "abc12345", GroupID: &gid})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["group_id"] != "分组已停用" {
		t.Fatalf("停用组应 422 fields.group_id，得到 %v", err)
	}
	if _, err := e.svc.Authenticate(ctx, authn.AudiencePublic, other, "abc12345"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("停用组被拒后不该留下账号：%v", err)
	}
	// 撞唯一约束会让测试共用的事务作废，放最后
	if _, err := e.svc.AdminCreateUser(actx, AdminCreateUserInput{Email: strings.ToUpper(email), Password: "abc12345"}); codeOf(err) != errs.Conflict {
		t.Fatalf("邮箱已存在应 409，得到 %v", err)
	}
}

// 批量生成：组已停用时提交任务回 422，fields.group_id = 「分组已停用」。
func TestPGGenerationRejectsDisabledGroup(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := asAdmin(ctx, uuid.New())
	gid, err := e.svc.CreateGroup(actx, "", "批量停用", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.SubmitGeneration(actx, GenerateInput{
		Count: 2, EmailPrefix: "ugd", EmailDomain: "example.test", GroupID: &gid, Reason: "压测账号批量准备",
	})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("停用组提交批量生成应 422，得到 %v", err)
	}
	if fieldsOf(err)["group_id"] != "分组已停用" {
		t.Fatalf("fields.group_id=%q want 分组已停用（err=%v）", fieldsOf(err)["group_id"], err)
	}
}

// 批量生成执行时复查：提交后组被停用，任务失败、Error 含「已停用」、一个账号都没生成。
func TestPGGenerationStopsWhenGroupDisabled(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := asAdmin(ctx, uuid.New())
	gid, err := e.svc.CreateGroup(actx, "", "批量中断", "")
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.svc.SubmitGeneration(actx, GenerateInput{
		Count: 2, EmailPrefix: "ugd", EmailDomain: "example.test", GroupID: &gid, Reason: "压测账号批量准备",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetGroupStatus(actx, gid, true); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunGenerationJob(ctx, job.ID); err != nil {
		t.Fatalf("RunGenerationJob 返回 nil（失败记在任务上）：%v", err)
	}
	got, err := e.svc.GetGenerationJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != JobFailed {
		t.Fatalf("status=%s want failed", got.Status)
	}
	if got.Error == nil || !strings.Contains(*got.Error, "已停用") {
		t.Fatalf("Error 应含「已停用」：%v", got.Error)
	}
	if got.Completed != 0 {
		t.Fatalf("completed=%d want 0", got.Completed)
	}
}

// 组里只剩已注销账号时：人数不算它、删组成功并把它解绑；还有正常成员时照旧 409。
// 修之前：已注销账号既改不了组（AssignGroup 409），又让删组一直 409「这个分组下还有用户」。
func TestPGDeleteGroupWithDeletedMember(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	gid, err := e.svc.CreateGroup(actx, "", "含注销账号的组", "")
	if err != nil {
		t.Fatal(err)
	}
	gone := e.mkUser(t, ctx, uniqEmail(t, "grpgone"), "Passw0rdLong1")
	live := e.mkUser(t, ctx, uniqEmail(t, "grplive"), "Passw0rdLong1")
	for _, u := range []User{gone, live} {
		if err := e.svc.AssignGroup(actx, u.ID, &gid); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.exec(ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, gone.ID); err != nil {
		t.Fatal(err)
	}
	usersOf := func() int64 {
		groups, err := e.svc.AdminListGroups(actx)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if g.ID == gid {
				return g.Users
			}
		}
		return -1
	}
	if n := usersOf(); n != 1 {
		t.Fatalf("组内人数不该算已注销账号：%d", n)
	}
	if err := e.svc.DeleteGroup(actx, gid); codeOf(err) != errs.Conflict {
		t.Fatalf("还有正常成员时应 409：%v", err)
	}
	if err := e.svc.AssignGroup(actx, live.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteGroup(actx, gid); err != nil {
		t.Fatalf("只剩已注销账号时应能删：%v", err)
	}
	if n := usersOf(); n != -1 {
		t.Fatalf("删了的组还在列表里：%d", n)
	}
	var left int64
	if err := e.row(ctx, `SELECT count(*) FROM users WHERE id = ? AND user_group_id IS NOT NULL`, gone.ID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatal("已注销账号应随删组解绑")
	}
}
