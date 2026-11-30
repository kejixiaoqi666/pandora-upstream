package service

import (
	"errors"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 没生成过卡密的模板：预检说物理删除、引用全 0；真删后模板与奖池都没了，审计留着名称。
func TestDeleteUnusedTemplatePurgesPG(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.asAdmin(ctx)
	tpl := e.mkTemplate(t, ctx, TemplateInput{Type: TypeMystery, Rewards: Rewards{Pool: []Prize{
		{Label: "一等", Weight: 1, Balance: dec("5")}, {Label: "二等", Weight: 9, Balance: dec("1")},
	}}})

	pre, err := e.svc.PreviewDeleteTemplate(admin, tpl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pre != (DeletePreview{Mode: DeletePurge}) {
		t.Fatalf("预检 %+v，期望物理删除、引用全 0", pre)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM gift_card_prizes WHERE template_id = ?`, tpl.ID); n != 2 {
		t.Fatalf("预检后奖池剩 %d 个，预检不该改数据", n)
	}

	mode, err := e.svc.DeleteTemplate(admin, tpl.ID)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}
	if n := e.count(t, ctx, `SELECT (SELECT count(*) FROM gift_card_templates WHERE id = ?) + (SELECT count(*) FROM gift_card_prizes WHERE template_id = ?)`, tpl.ID, tpl.ID); n != 0 {
		t.Fatalf("物理删除后还剩 %d 行", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND data->>'name' = ? AND data->>'mode' = 'purge'`,
		ActionTemplateDeleted, tpl.ID, tpl.Name); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}
	_, err = e.svc.DeleteTemplate(admin, tpl.ID)
	mustCode(t, err, errs.NotFound)

	// 用户端主体不能删
	_, err = e.svc.DeleteTemplate(asUser(ctx, e.mkUser(t, ctx)), tpl.ID)
	mustCode(t, err, errs.Forbidden)
}

// 生成过卡密、兑换过的模板：预检说软删并给出批次、卡密、兑换数；删后归档留行，没兑换的卡密不能再兑，
// 兑换记录与「我的礼品卡」照常显示原名，默认列表没有、deleted=1 能看到删除人；不能再改、再删、再生码。
func TestDeleteUsedTemplateSoftDeletesPG(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.asAdmin(ctx)
	tpl := e.mkTemplate(t, ctx, TemplateInput{Type: TypeGeneral, Rewards: Rewards{Balance: dec("1")}})
	codes := e.mkCodes(t, ctx, tpl.ID, 3, nil)
	user := e.mkUser(t, ctx)
	if _, err := e.redeem(ctx, user, codes[0], nil); err != nil {
		t.Fatal(err)
	}

	pre, err := e.svc.PreviewDeleteTemplate(admin, tpl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pre != (DeletePreview{Mode: DeleteSoft, Batches: 1, Codes: 3, Redeemed: 1}) {
		t.Fatalf("预检 %+v，期望软删、1 批 3 张、兑换 1 次", pre)
	}
	mode, err := e.svc.DeleteTemplate(admin, tpl.ID)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM gift_card_templates WHERE id = ? AND status = 'archived' AND deleted_by = ? AND deleted_at IS NOT NULL`,
		tpl.ID, e.admin); n != 1 {
		t.Fatal("软删后应归档并记删除人")
	}

	// 没兑换的卡密不能再兑，码不被用掉
	if _, err := e.redeem(ctx, e.mkUser(t, ctx), codes[1], nil); err == nil {
		t.Fatal("已删除模板的卡密还能兑换")
	}
	if st := e.codeStatus(t, ctx, codes[1]); st != CodeUnused {
		t.Fatalf("兑换被拒后码状态 %s", st)
	}

	// 原名照常显示
	mine, err := e.svc.MyRedemptions(asUser(ctx, user))
	if err != nil || len(mine) != 1 || mine[0].TemplateName != tpl.Name {
		t.Fatalf("我的礼品卡 %+v err=%v", mine, err)
	}
	usages, err := e.svc.ListUsages(admin, &tpl.ID)
	if err != nil || len(usages) != 1 || usages[0].TemplateName != tpl.Name {
		t.Fatalf("使用记录 %+v err=%v", usages, err)
	}

	live, err := e.svc.ListTemplates(admin, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range live {
		if x.ID == tpl.ID {
			t.Fatal("默认列表里还有已删除的模板")
		}
	}
	gone, err := e.svc.ListTemplates(admin, true)
	if err != nil || len(gone) != 1 || gone[0].ID != tpl.ID {
		t.Fatalf("deleted 列表 %+v err=%v", gone, err)
	}
	if gone[0].DeletedAt == nil || gone[0].DeletedByEmail == nil || *gone[0].DeletedByEmail != e.users.emails[e.admin] || gone[0].CodeUsed != 1 {
		t.Fatalf("删除人、时间与码数 %+v", gone[0])
	}

	id := tpl.ID
	if _, err := e.svc.SaveTemplate(admin, TemplateInput{ID: &id, Name: tpl.Name, Type: TypeGeneral, Status: TemplateActive,
		Rewards: Rewards{Balance: dec("1")}}); !errors.Is(err, ErrTemplateDeleted) {
		t.Fatalf("改已删除的模板 %v", err)
	}
	if _, err := e.svc.DeleteTemplate(admin, tpl.ID); !errors.Is(err, ErrTemplateDeleted) {
		t.Fatalf("再删 %v", err)
	}
	if _, err := e.svc.PreviewDeleteTemplate(admin, tpl.ID); !errors.Is(err, ErrTemplateDeleted) {
		t.Fatalf("再预检 %v", err)
	}
	_, err = e.svc.GenerateCodes(admin, GenerateInput{TemplateID: tpl.ID, Count: 1})
	mustCode(t, err, errs.Conflict)
}
