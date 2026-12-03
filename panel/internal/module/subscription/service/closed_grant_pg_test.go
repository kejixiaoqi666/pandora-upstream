package service

// 续费窗口已关、只靠独立节点授权服务的订阅（第 97 项）：后台终止、用户端链接与换链接、我的独立节点状态、拉取查管理员名单的次数，
// 节点购买加锁的语句条数（C3 第四轮补审）。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

// closeWithGrant 让 setupPull 那份订阅过期 31 天，冻住的那一期用了 used，绑上一条 72 小时后到期的独立节点授权，
// 再走真实的到期扫描关窗（有授权，不吊销链接）。返回授权所在的节点。
func closeWithGrant(t *testing.T, de *deliveryEnv, ctx context.Context, user uuid.UUID, sub Subscription, used int64) uuid.UUID {
	t.Helper()
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	de.svc.UseGrantNodes(gn)
	node := grantNode(t, de.env, ctx, gn, "closed-node")
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	exp := time.Now().Add(72 * time.Hour)
	if _, err := de.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: user, SubscriptionID: &sub.ID, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	de.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '61 days',
		current_period_end = now() - interval '31 days' WHERE id = ?`, sub.ID)
	de.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '61 days', period_end = now() - interval '31 days'
		WHERE subscription_id = ?`, sub.ID)
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, used)
	if _, err := de.svc.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND renewal_closed_at IS NOT NULL`, sub.ID); n != 1 {
		t.Fatal("到期扫描应已关窗")
	}
	return node
}

// 自然到期关窗、还靠授权服务的订阅，后台照样能终止：吊销链接、解绑授权、出名单、拉取被拒；终止过的再终止回 409。
// 改前「expired 且关窗」一律当已终止，回 ErrAlreadyTerminated，原链接照样能拉、名单里还有它。
func TestAdminTerminateAfterNaturalClosePG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	closeWithGrant(t, de, ctx, user, sub, gib)
	if !inServing(t, de.env, ctx, sub.ID) {
		t.Fatal("前提：关窗后有授权、流量没用完应在名单")
	}
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	if _, err := de.svc.AdminTerminate(admin, sub.ID, "关窗后停掉"); err != nil {
		t.Fatalf("自然关窗、还在服务的订阅应能终止，得 %v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 0 {
		t.Fatalf("终止后还有 %d 条有效凭据", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM node_grants WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 0 {
		t.Fatalf("终止后还有 %d 条授权绑在它上面", n)
	}
	if inServing(t, de.env, ctx, sub.ID) {
		t.Fatal("终止后不该在名单")
	}
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("终止后原链接应拉不到，得 %v", err)
	}
	if _, err := de.svc.AdminTerminate(admin, sub.ID, "再终止一次"); !errors.Is(err, ErrAlreadyTerminated) {
		t.Fatalf("终止过的再终止应 ErrAlreadyTerminated，得 %v", err)
	}
}

// 升级前关窗时链接已被吊销、还靠授权服务的订阅：用户端看不到链接，用户自己换一次就有新链接，新链接能拉、列表里看得到。
// 后台换链接同样能拉。关窗后没在服务的那份照旧不能换，提示里不说「续费后原链接会自动恢复」（关窗后不能续费）。
// 改前 MyRotate 只认生效中的，回「续费后原链接会自动恢复」；LinksByUser 只列窗口没关的。
func TestClosedGrantOnlyUserRotatesPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	closeWithGrant(t, de, ctx, user, sub, gib)
	// 模拟升级前：关窗时链接已被吊销
	if _, err := de.svc.repo.RevokeCredentialsOnClose(ctx, []uuid.UUID{sub.ID}, time.Now(), RevokedRenewalClosed); err != nil {
		t.Fatal(err)
	}
	uctx := userCtx(ctx, user)
	listed := func() bool {
		t.Helper()
		links, err := de.svc.MyLinks(uctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range links {
			if l.SubscriptionID == sub.ID {
				return true
			}
		}
		return false
	}
	if listed() {
		t.Fatal("前提：链接已吊销，列表里不该有它")
	}
	url, err := de.svc.MyRotate(uctx, sub.ID)
	if err != nil {
		t.Fatalf("关窗后还在服务的那份应能自己换链接，得 %v", err)
	}
	fresh := strings.TrimPrefix(url, testBaseURL+"/"+testPrefix+"/")
	if _, err := pull(de, ctx, fresh, testPrefix); err != nil {
		t.Fatalf("换出的新链接应能拉：%v", err)
	}
	if !listed() {
		t.Fatal("换链接后用户端应看得到这份的链接")
	}
	// 冻住的流量用完：不在服务，列表里也不列（候选按名单口径筛）
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, 10*gib)
	if listed() {
		t.Fatal("关窗、冻住的流量用完的那份不在服务，列表里不该有它")
	}
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, gib)
	// 后台换链接（还在服务的照常换，RUNBOOK 升级说明让管理员这样处理）：新链接同样能拉
	if _, err := de.svc.AdminRotate(adminCtx(ctx, newUser(t, de.env, ctx)), sub.ID, "升级后补发链接"); err != nil {
		t.Fatalf("后台换链接：%v", err)
	}
	if _, err := pull(de, ctx, de.tokenOf(t, ctx, sub.ID), testPrefix); err != nil {
		t.Fatalf("后台换出的新链接应能拉：%v", err)
	}

	// 对照：关窗、没有授权（不在服务）的那份不能换，提示不提续费
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	ended := provision(t, de.env, ctx, user, planID, versionID, "")
	endSub(t, de.env, ctx, ended.ID)
	_, err = de.svc.MyRotate(uctx, ended.ID)
	if err == nil || errors.Is(err, ErrRotateWhileExpired) || strings.Contains(err.Error(), "续费") {
		t.Fatalf("关窗、不在服务的那份应拒绝且不提续费，得 %v", err)
	}
}

// 我的独立节点：绑的那份过期或关窗、冻住的流量用完时显示暂停（与名单同一个判断）；流量还有剩的显示在用。
// 改前不在生效期的一律显示「在用」。
func TestMyNodeGrantFrozenExhaustedPausedPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	u := newUser(t, e, ctx)
	admin := adminCtx(ctx, newUser(t, e, ctx))
	sub := provision(t, e, ctx, u, plan, ver, "")
	n := grantNode(t, e, ctx, gn, "frozen-node")
	exp := time.Now().Add(72 * time.Hour)
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &sub.ID, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		mine, err := e.svc.MyNodeGrants(ctx, u)
		if err != nil || len(mine) != 1 {
			t.Fatalf("我的独立节点 %+v %v", mine, err)
		}
		return mine[0].State
	}
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
		current_period_end = now() - interval '2 days' WHERE id = ?`, sub.ID)
	e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '32 days', period_end = now() - interval '2 days'
		WHERE subscription_id = ?`, sub.ID)
	setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle, gib)
	if got := state(); got != MyNodeGrantActive {
		t.Fatalf("过期、流量还有剩应显示在用，得 %s", got)
	}
	setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle, 10*gib)
	if got := state(); got != MyNodeGrantPaused {
		t.Fatalf("过期、冻住的流量用完应显示暂停，得 %s", got)
	}
	e.exec(t, ctx, `UPDATE subscriptions SET renewal_closed_at = now() WHERE id = ?`, sub.ID)
	if got := state(); got != MyNodeGrantPaused {
		t.Fatalf("关窗、冻住的流量用完应显示暂停，得 %s", got)
	}
	setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle, gib)
	if got := state(); got != MyNodeGrantActive {
		t.Fatalf("关窗、流量还有剩应显示在用，得 %s", got)
	}
}

// 只靠授权服务的拉取先不带管理员名单查：普通用户能拉时不读管理员名单；管理员流量用完也照样能拉（管理员不看流量）。
// 改前每次 grant_only 拉取都先读一遍管理员名单。
func TestPullGrantOnlyReadsAdminsOnlyWhenNeededPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	admins := &fakeAdmins{}
	de.svc.UseAdmins(admins)
	closeWithGrant(t, de, ctx, user, sub, gib)
	before := admins.callCount()
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatalf("关窗后有授权、流量没用完应能拉：%v", err)
	}
	if got := admins.callCount() - before; got != 0 {
		t.Fatalf("普通用户能拉时不该读管理员名单，读了 %d 次", got)
	}
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, 10*gib)
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("普通用户冻住的流量用完应拒，得 %v", err)
	}
	admins.set(user, true)
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatalf("管理员不看流量，用完也应能拉：%v", err)
	}
}

// 节点购买加锁（LockNodePurchase）的 SQL 条数与名下订阅份数无关：候选订阅一条语句锁齐，不逐份锁。
func TestNodePurchaseLockStatementCountPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	n := grantNode(t, e, ctx, gn, "lock-count-node")
	sellNode(t, e, ctx, n, plan)
	count := func(subs int) int64 {
		t.Helper()
		u := newUser(t, e, ctx)
		var first Subscription
		for i := range subs {
			s := provision(t, e, ctx, u, plan, ver, "")
			if i == 0 {
				first = s
			}
		}
		stats := reqstats.New()
		if _, _, _, err := e.svc.LockNodePurchase(reqstats.With(ctx, stats), u, n, first.ID); err != nil {
			t.Fatal(err)
		}
		return stats.SQLCount()
	}
	if one, four := count(1), count(4); one != four {
		t.Fatalf("名下 1 份 %d 条，4 份 %d 条：在逐份加锁", one, four)
	}
}

// 后台换链接只给还用得上的那份：续费窗口已关、又不在服务的（后台终止过的，授权已解绑）拒绝，不签新凭据，
// 免得新凭据让已终止的订阅在续费改放时又算「能用」（bindingUsable 看有效凭据）。
// 对照：关窗、链接在升级前被吊销、但还靠独立节点服务的那份，后台照常换（RUNBOOK 第 21 章的补救路径）。
// 改前 AdminRotate 不看状态，终止过的也换。
func TestAdminRotateRejectsEndedNotServingPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	activeCreds := func(id uuid.UUID) int {
		t.Helper()
		return countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, id)
	}

	// 对照：关窗、链接已吊销、还在服务 → 能换
	closeWithGrant(t, de, ctx, user, sub, gib)
	if _, err := de.svc.repo.RevokeCredentialsOnClose(ctx, []uuid.UUID{sub.ID}, time.Now(), RevokedRenewalClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := de.svc.AdminRotate(admin, sub.ID, "升级后补发链接"); err != nil {
		t.Fatalf("关窗但还在服务的那份应能换：%v", err)
	}
	if n := activeCreds(sub.ID); n != 1 {
		t.Fatalf("换后应有 1 条有效凭据，得 %d", n)
	}

	// 后台终止过的（同一用户另一份）→ 拒绝，不签新凭据
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	ended := provision(t, de.env, ctx, user, planID, versionID, "")
	if _, err := de.svc.AdminTerminate(admin, ended.ID, "终止"); err != nil {
		t.Fatal(err)
	}
	if _, err := de.svc.AdminRotate(admin, ended.ID, "终止后再换"); !errors.Is(err, ErrRotateWhileEnded) {
		t.Fatalf("终止过的应拒绝换链接，得 %v", err)
	}
	if n := activeCreds(ended.ID); n != 0 {
		t.Fatalf("被拒后不该有有效凭据，得 %d", n)
	}
}

// 历史数据（d721aa2f 之前后台能给终止过的订阅换链接）：终止之后又有一条有效凭据。这份订阅明确终止过，
// 节点购买履约的 bindingUsable 不能因为有效凭据就把它当「能用」、把授权放回去；后台还能再终止一次把凭据清掉。
// 改前 bindingUsable 只看有效凭据，判成能用。
func TestBindingUsableRejectsTerminatedWithLegacyCredentialPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	if _, err := de.svc.AdminTerminate(admin, sub.ID, "终止"); err != nil {
		t.Fatal(err)
	}
	// 模拟旧版后台换链接：直接签一条有效凭据
	m, err := de.svc.loadSub(ctx, sub.ID, nil, repo.NoLock)
	if err != nil {
		t.Fatal(err)
	}
	if err := de.svc.issueCredential(ctx, m); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 1 {
		t.Fatalf("前提：终止后又有 1 条有效凭据，得 %d", n)
	}
	usable, err := de.svc.bindingUsable(ctx, user, sub.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if usable {
		t.Fatal("明确终止过的订阅即使有有效凭据也不能算「能用」")
	}
	if _, err := de.svc.AdminTerminate(admin, sub.ID, "再终止一次清掉凭据"); err != nil {
		t.Fatalf("还有有效凭据的终止过的订阅应能再终止：%v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 0 {
		t.Fatalf("再终止后应没有有效凭据，得 %d", n)
	}
}

// 后台终止的两种残留各一例（HasTerminateLeftovers 两半各自守着）：
//   - 关窗、授权还在、凭据已吊销（升级前关窗）：能终止，授权解绑，出名单；
//   - 关窗、授权已收回、凭据有效：能终止，凭据清零。
func TestAdminTerminateEachLeftoverPG(t *testing.T) {
	t.Run("只剩授权", func(t *testing.T) {
		de, ctx, user, sub, _ := setupPull(t)
		closeWithGrant(t, de, ctx, user, sub, gib)
		if _, err := de.svc.repo.RevokeCredentialsOnClose(ctx, []uuid.UUID{sub.ID}, time.Now(), RevokedRenewalClosed); err != nil {
			t.Fatal(err)
		}
		if _, err := de.svc.AdminTerminate(adminCtx(ctx, newUser(t, de.env, ctx)), sub.ID, "终止"); err != nil {
			t.Fatalf("还绑着授权的应能终止：%v", err)
		}
		if n := countRows(t, de.env, ctx, `SELECT count(*) FROM node_grants WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 0 {
			t.Fatalf("终止后还有 %d 条授权绑在它上面", n)
		}
		if inServing(t, de.env, ctx, sub.ID) {
			t.Fatal("终止后不该在名单")
		}
	})
	t.Run("只剩凭据", func(t *testing.T) {
		de, ctx, user, sub, _ := setupPull(t)
		closeWithGrant(t, de, ctx, user, sub, gib)
		admin := adminCtx(ctx, newUser(t, de.env, ctx))
		de.exec(t, ctx, `UPDATE node_grants SET status = 'revoked', revoked_at = now() WHERE subscription_id = ? AND status = 'active'`, sub.ID)
		if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 1 {
			t.Fatalf("前提：关窗时有授权，链接没吊销，得 %d 条", n)
		}
		if _, err := de.svc.AdminTerminate(admin, sub.ID, "终止"); err != nil {
			t.Fatalf("还有有效凭据的应能终止：%v", err)
		}
		if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 0 {
			t.Fatalf("终止后还有 %d 条有效凭据", n)
		}
	})
}

// 别误伤自然关窗（C3 第六轮补审）：关窗时链接已以 renewal_window_closed 吊销、还靠授权服务的那份，后台换一次、用户再换一次，
// 吊销原因各一条 renewal_window_closed 与 rotated，都不是终止；bindingUsable 应判能用，独立节点续费照放回这份。
// 守着 ClosedLinkUsable 的终止原因表：把它放宽成「除 rotated 以外都算终止」这类写法时这条会红。
func TestBindingUsableKeepsNaturalCloseAfterRotationsPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	closeWithGrant(t, de, ctx, user, sub, gib)
	if _, err := de.svc.repo.RevokeCredentialsOnClose(ctx, []uuid.UUID{sub.ID}, time.Now(), RevokedRenewalClosed); err != nil {
		t.Fatal(err)
	}
	if _, err := de.svc.AdminRotate(adminCtx(ctx, newUser(t, de.env, ctx)), sub.ID, "升级后补发链接"); err != nil {
		t.Fatalf("后台换链接：%v", err)
	}
	if _, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatalf("用户换链接：%v", err)
	}
	// 后台换时已没有有效凭据（关窗时吊销了），只签新的；用户换时吊销后台签的那条
	for _, reason := range []string{RevokedRenewalClosed, rotateReason} {
		if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'revoked'
			AND revoked_reason = ?`, sub.ID, reason); n != 1 {
			t.Fatalf("前提：以 %s 吊销的凭据应有 1 条，得 %d", reason, n)
		}
	}
	usable, err := de.svc.bindingUsable(ctx, user, sub.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !usable {
		t.Fatal("自然关窗、换过链接、还在服务的那份应算能用")
	}
}
