package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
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

// 套餐软删之后，套餐卡既不能新开、也不能续期（PR #79 审查阻塞 3），码仍是 unused；新建模板也不能再引用它。
// 修之前新用户兑换新开了一份，老用户兑换续了一期。
func TestPlanCardOnDeletedPlanPG(t *testing.T) {
	e, ctx := newEnv(t)
	newUser, oldUser := e.mkUser(t, ctx), e.mkUser(t, ctx)
	planID, versionID, priceID := e.mkPlan(t, ctx, 3000)
	sub := e.mkSub(t, ctx, oldUser, planID, versionID, priceID)
	tpl := e.mkTemplate(t, ctx, TemplateInput{Type: TypePlan, Rewards: Rewards{PlanID: &planID, PriceID: &priceID}})
	codes := e.mkCodes(t, ctx, tpl.ID, 2, nil)
	// 与 catalog repo.SoftDeletePlan 同样的写法
	e.mustExec(t, ctx, `UPDATE plans SET deleted_at = now(), visibility = 'hidden', recommended = false,
		allow_new_purchase = false, allow_renewal = false, allow_upgrade = false, row_version = row_version + 1 WHERE id = ?`, planID)

	if _, err := e.redeem(ctx, newUser, codes[0], nil); errs.As(err) == nil || errs.As(err).Code != errs.ValidationFailed {
		t.Fatalf("已删除的套餐经套餐卡新开应拒，得 %v", err)
	}
	before := e.subOf(t, ctx, sub.ID).PeriodEnd
	if _, err := e.redeem(ctx, oldUser, codes[1], nil); err == nil {
		t.Fatalf("已删除的套餐经套餐卡续了期：%s → %s", before, e.subOf(t, ctx, sub.ID).PeriodEnd)
	}
	if got := e.subOf(t, ctx, sub.ID).PeriodEnd; !got.Equal(before) {
		t.Fatalf("到期被改了：%s → %s", before, got)
	}
	for _, c := range codes {
		if st := e.codeStatus(t, ctx, c); st != "unused" {
			t.Fatalf("被拒的码应仍是 unused，得 %s", st)
		}
	}
	_, err := e.svc.SaveTemplate(e.asAdmin(ctx), TemplateInput{Name: "引用已删套餐", Type: TypePlan, Rewards: Rewards{PlanID: &planID, PriceID: &priceID}})
	if ae := errs.As(err); ae == nil || ae.Code != errs.ValidationFailed || !strings.Contains(ae.Fields["rewards"], "已删除") {
		t.Fatalf("新建模板引用已删除的套餐应 422，得 %v", err)
	}
}

// 删模板的事务还没提交时来兑换、生码：都等它提交，再按已删除拒绝（PR #79 审查建议：兑换与生码给模板加共享锁）。
// 没有共享锁时兑换读到的是删除前的「在用」，等外键检查放行后照样兑出余额。
func TestRedeemAndGenerateWaitForTemplateDeletePG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	tpl := e.mkTemplate(t, ctx, TemplateInput{Type: TypeGeneral, Rewards: Rewards{Balance: dec("3")}})
	code := e.mkCodes(t, ctx, tpl.ID, 2, nil)[0]
	user := e.mkUser(t, ctx)

	locked, release, deleted := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		deleted <- e.txm.Do(ctx, func(ctx context.Context) error {
			if err := e.exec(ctx, `SELECT 1 FROM gift_card_templates WHERE id = ? FOR UPDATE`, tpl.ID); err != nil {
				return err
			}
			if err := e.exec(ctx, `UPDATE gift_card_templates SET deleted_at = now(), deleted_by = ?, status = 'archived' WHERE id = ?`, e.admin, tpl.ID); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	redeemed, generated := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := e.redeem(ctx, user, code, nil)
		redeemed <- err
	}()
	go func() {
		_, err := e.svc.GenerateCodes(e.asAdmin(ctx), GenerateInput{TemplateID: tpl.ID, Count: 1, Prefix: "W"})
		generated <- err
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := <-redeemed; err == nil {
		t.Fatal("删除提交后兑换应被拒，实际兑出了")
	}
	if err := <-generated; errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("删除提交后生码应 409，得 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM gift_card_redemptions`); n != 0 {
		t.Fatalf("兑换流水 %d 条，期望 0", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM gift_card_codes WHERE template_id = ?`, tpl.ID); n != 2 {
		t.Fatalf("卡密 %d 张，删除后不该再生出码", n)
	}
}

// planGate 包住真 catalog，让兑换停在读套餐的前后：beforeLock 为真停在给套餐行加共享锁之前，否则停在读完套餐之后。
type planGate struct {
	Catalog
	beforeLock       bool
	paused, released chan struct{}
}

func (g *planGate) PlanDeleted(ctx context.Context, id uuid.UUID) (bool, error) {
	if g.beforeLock {
		close(g.paused)
		<-g.released
	}
	return g.Catalog.PlanDeleted(ctx, id)
}

func (g *planGate) PlansByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.Plan, error) {
	p, err := g.Catalog.PlansByIDs(ctx, ids)
	if !g.beforeLock {
		close(g.paused)
		<-g.released
	}
	return p, err
}

// 兑换套餐卡与删套餐并发（PR #79 补审应改 1）：兑换给套餐行加共享锁并持到发放提交，与删套餐串行。
//   - 兑换已读到套餐：删套餐等兑换提交后才软删，兑换照常开出（先到先得，开出时套餐还没删）；
//   - 删套餐先提交：兑换读到已删除，拒绝，码仍是 unused。
//
// 修之前兑换读套餐不加锁，前一种删套餐立即提交，兑换随后照样把码用掉、开出一份已删除的套餐。
func TestRedeemPlanCardVsPlanDeletePG(t *testing.T) {
	for _, beforeLock := range []bool{false, true} {
		e, ctx := newCommitEnv(t)
		user := e.mkUser(t, ctx)
		planID, _, priceID := e.mkPlan(t, ctx, 3000)
		tpl := e.mkTemplate(t, ctx, TemplateInput{Type: TypePlan, Rewards: Rewards{PlanID: &planID, PriceID: &priceID}})
		code := e.mkCodes(t, ctx, tpl.ID, 1, nil)[0]
		cat := e.svc.catalog.(*catalogsvc.Service)
		gate := &planGate{Catalog: cat, beforeLock: beforeLock, paused: make(chan struct{}), released: make(chan struct{})}
		e.svc.catalog = gate

		redeemed := make(chan error, 1)
		go func() {
			_, err := e.redeem(ctx, user, code, nil)
			redeemed <- err
		}()
		<-gate.paused
		deleted := make(chan error, 1)
		var mode string
		go func() {
			var err error
			mode, err = cat.DeletePlan(e.asAdmin(ctx), planID)
			deleted <- err
		}()
		if beforeLock {
			// 兑换还没碰套餐行：删除直接提交，之后兑换读到已删除
			if err := <-deleted; err != nil {
				t.Fatal(err)
			}
			close(gate.released)
			if err := <-redeemed; errs.As(err) == nil || errs.As(err).Code != errs.ValidationFailed {
				t.Fatalf("删套餐提交后兑换应被拒，得 %v", err)
			}
			if st := e.codeStatus(t, ctx, code); st != "unused" {
				t.Fatalf("被拒的码应仍是 unused，得 %s", st)
			}
			continue
		}
		// 兑换持着套餐行的共享锁：删除卡在锁上，兑换提交后才轮到它
		select {
		case err := <-deleted:
			close(gate.released)
			t.Fatalf("兑换持锁期间删套餐不该提交（%s，%v；兑换 %v）", mode, err, <-redeemed)
		case <-time.After(300 * time.Millisecond):
		}
		close(gate.released)
		if err := <-redeemed; err != nil {
			t.Fatalf("先拿到锁的兑换应照常开出，得 %v", err)
		}
		if err := <-deleted; err != nil || mode != catalogsvc.DeleteSoft {
			t.Fatalf("兑换提交后删套餐应软删（已有订阅引用），得 %s %v", mode, err)
		}
		if st := e.codeStatus(t, ctx, code); st != "used" {
			t.Fatalf("码应已用，得 %s", st)
		}
		if n := e.count(t, ctx, `SELECT count(*) FROM subscriptions WHERE user_id = ? AND plan_id = ?`, user, planID); n != 1 {
			t.Fatalf("应开出 1 份，得 %d", n)
		}
	}
}
