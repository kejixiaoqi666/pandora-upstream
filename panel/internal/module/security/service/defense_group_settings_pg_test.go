package service

// 防御开关按权限组覆盖（DEF-701「按节点组开关」，迁移 00081）的 PostgreSQL 集成测试。
//
// 合并规则与 pdnd 的 defense_panel.go 一致：一台服务器的有效开关 = 全局与它挂着的每个池覆盖，
// 逐级取最保守的一档（off < monitor < enforce）。修订号取全局与命中覆盖里最大的下发修订号。

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// seedDefensePool 建一个权限组并挂一个服务器 id 为 nil 的草稿节点（node 必须有归属才能进池）。
// 返回池 id；节点可以在测试里再挪到别的池。
func seedDefensePool(t *testing.T, ctx context.Context, e *trafficEnv, status string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	var pool uuid.UUID
	if err := e.row(ctx, `INSERT INTO node_pools (code, name, status) VALUES (?, ?, ?) RETURNING id`,
		poolRandName(t, "dpool"), poolRandName(t, "防御池"), status).Scan(&pool); err != nil {
		t.Fatal(err)
	}
	var node uuid.UUID
	if err := e.row(ctx, `WITH n AS (INSERT INTO nodes (name) VALUES (?) RETURNING id), m AS (INSERT INTO node_pool_members (node_id, pool_id) SELECT id, ?::uuid FROM n) SELECT id FROM n`, poolRandName(t, "dnode"), pool).Scan(&node); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE nodes SET server_id = NULL WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	return pool, node
}

// put 是写一份池覆盖的便捷入口。
func putGroup(t *testing.T, svc *Service, ctx context.Context, pool uuid.UUID, mode string, note string) DefenseGroupSettings {
	t.Helper()
	got, err := svc.UpsertDefenseGroupSettings(ctx, DefenseGroupInput{
		PoolID: pool, Mode: mode, Level2: mode, Level3: mode, Level4: mode, Level5: mode, Note: note,
	})
	if err != nil {
		t.Fatalf("写池覆盖 %s：%v", mode, err)
	}
	return got
}

// 覆盖的增改撤：版号递增、下发修订号单调递增、列表与删除的行为，且都写审计。
func TestDefenseGroupSettingsCRUDAndAuditPG(t *testing.T) {
	svc, e, ctx, admin := newDefenseSettingsEnv(t)
	pool, _ := seedDefensePool(t, ctx, e, "active")

	first := putGroup(t, svc, ctx, pool, DefenseModeMonitor, "先观察一周")
	if first.Revision != 1 || first.PoolName == "" || first.Disabled || first.Mode != DefenseModeMonitor {
		t.Fatalf("首次写入应得第 1 版并带池名：%+v", first)
	}
	second := putGroup(t, svc, ctx, pool, DefenseModeEnforce, "观察没异常，放宽")
	if second.Revision != 2 {
		t.Fatalf("再写一次应是第 2 版：%+v", second)
	}

	list, err := svc.DefenseGroupSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].PoolID != pool || list[0].Mode != DefenseModeEnforce || list[0].Note != "观察没异常，放宽" {
		t.Fatalf("列表不对：%+v", list)
	}

	// 内容和已存的一样：不推进版号、不写审计
	same := putGroup(t, svc, ctx, pool, DefenseModeEnforce, "再点一次保存")
	if same.Revision != 2 {
		t.Fatalf("内容没变不该推进版号：%+v", same)
	}
	var n int64
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefenseGroupSettingsUpdate, admin).Scan(&n); err != nil || n != 2 {
		t.Fatalf("应只有 2 条更新审计：%d %v", n, err)
	}
	var data string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND data->>'revision' = ?`, ActionDefenseGroupSettingsUpdate, strconv.FormatInt(second.Revision, 10)).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"reason": "观察没异常，放宽"`, `"mode": "monitor"`, `"mode": "enforce"`, `"pool_id"`} {
		if !contains(data, want) {
			t.Fatalf("审计数据缺 %s：%s", want, data)
		}
	}

	// 撤掉：删一行、写一条删除审计；再删一次 404
	if err := svc.DeleteDefenseGroupSettings(ctx, pool, "不再单独限制"); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionDefenseGroupSettingsDelete).Scan(&n); err != nil || n != 1 {
		t.Fatalf("应写 1 条删除审计：%d %v", n, err)
	}
	var ee *errs.Error
	if err := svc.DeleteDefenseGroupSettings(ctx, pool, "再删一次"); !errors.As(err, &ee) || ee.Code != errs.NotFound {
		t.Fatalf("重复删除应 404：%v", err)
	}
	// 删除的原因选填，只拦超长（校验在查库之前）
	if err := svc.DeleteDefenseGroupSettings(ctx, pool, strings.Repeat("改", 201)); !errors.As(err, &ee) || ee.Code != errs.ValidationFailed || ee.Fields["note"] == "" {
		t.Fatalf("删除原因超长应 422：%v", err)
	}
}

// 列表按池名不分大小写排序，同名再按池 id 的字节序（与迁入前 SQL 的 ORDER BY lower(name), id 同口径；池名现由 node 给，排序在本模块做）。
func TestDefenseGroupSettingsOrderPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	suffix := poolRandName(t, "")
	pool := func(name string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := e.row(ctx, `INSERT INTO node_pools (code, name, status) VALUES (?, ?, 'active') RETURNING id`, poolRandName(t, "dord"), name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		putGroup(t, svc, ctx, id, DefenseModeMonitor, "")
		return id
	}
	gamma, beta, alpha := pool("dg-gamma-"+suffix), pool("dg-Beta-"+suffix), pool("dg-alpha-"+suffix)
	same1, same2 := pool("dg-same-"+suffix), pool("dg-SAME-"+suffix)
	if bytes.Compare(same1[:], same2[:]) > 0 {
		same1, same2 = same2, same1
	}
	want := []uuid.UUID{alpha, beta, gamma, same1, same2}
	mine := map[uuid.UUID]bool{}
	for _, id := range want {
		mine[id] = true
	}
	list, err := svc.DefenseGroupSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for _, g := range list {
		if mine[g.PoolID] {
			got = append(got, g.PoolID)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("顺序应是 alpha、Beta、gamma，同名按 id：得 %v，期望 %v", got, want)
	}
}

// 覆盖合并：一台服务器挂两个池时逐级取最保守；没有覆盖的服务器用全局；每级的修订号都单调递增。
func TestEffectiveDefenseMergesPoolsPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	enableDefense(t, ctx, e) // 全局关着时合并结果一律是 off，看不出逐级取最保守
	g1, _ := seedDefensePool(t, ctx, e, "active")
	g2, _ := seedDefensePool(t, ctx, e, "active")
	// 两台服务器：A 在两个池里（同机两个节点），B 不在任何池里
	sa := seedTrafficServer(t, ctx, e)
	sb := seedTrafficServer(t, ctx, e)
	var na, nb uuid.UUID
	if err := e.row(ctx, `WITH n AS (INSERT INTO nodes (name, server_id) VALUES (?, ?) RETURNING id), m AS (INSERT INTO node_pool_members (node_id, pool_id) SELECT id, ?::uuid FROM n) SELECT id FROM n`, poolRandName(t, "n"), sa, g1).Scan(&na); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `WITH n AS (INSERT INTO nodes (name, server_id) VALUES (?, ?) RETURNING id), m AS (INSERT INTO node_pool_members (node_id, pool_id) SELECT id, ?::uuid FROM n) SELECT id FROM n`, poolRandName(t, "n"), sa, g2).Scan(&nb); err != nil {
		t.Fatal(err)
	}
	before, err := svc.EffectiveDefenseSettings(ctx, []uuid.UUID{sa, sb})
	if err != nil {
		t.Fatal(err)
	}
	if before[sa].Mode != DefenseModeEnforce || before[sa].Level3 != "monitor" || before[sb].Level4 != "monitor" {
		t.Fatalf("没有覆盖时应等于全局：%+v", before)
	}

	// 池 1 放宽（全部 enforce），池 2 收紧（L3 off）：服务器 A 的 L3 应取 off，其余取池 1 的 enforce
	putGroup(t, svc, ctx, g1, DefenseModeEnforce, "池 1 放宽")
	putGroup(t, svc, ctx, g2, "monitor", "池 2 先观察")
	if err := e.exec(ctx, `UPDATE node_defense_group_settings SET level3 = 'off' WHERE pool_id = ?`, g2); err != nil {
		t.Fatal(err)
	}
	got, err := svc.EffectiveDefenseSettings(ctx, []uuid.UUID{sa, sb})
	if err != nil {
		t.Fatal(err)
	}
	a := got[sa]
	if a.Mode != "monitor" || a.Level2 != "monitor" || a.Level3 != "off" || a.Level4 != "monitor" {
		t.Fatalf("两个池应逐级取最保守：%+v", a)
	}
	// 不在池里的服务器档位不变；修订号会跟着前进（池覆盖变动也推进全局下发修订号，见 BumpDefenseGroupRevision）
	if got[sb].Mode != DefenseModeEnforce || got[sb].Level3 != "monitor" || got[sb].Revision < before[sb].Revision {
		t.Fatalf("不在池里的服务器档位不该受影响：%+v", got[sb])
	}
	if a.Revision <= before[sa].Revision {
		t.Fatalf("有覆盖后下发修订号必须变大：%d → %d", before[sa].Revision, a.Revision)
	}

	// 撤掉收紧的那个池：A 回到「池 1 的 enforce 与全局的 monitor 逐级取最低」，即 enforce 但 L3 仍是 monitor；
	// 修订号继续变大（不能因为回退到更早的 push_revision 而倒退）。
	if err := svc.DeleteDefenseGroupSettings(ctx, g2, "池 2 不再单独限制"); err != nil {
		t.Fatal(err)
	}
	after, err := svc.EffectiveDefenseSettings(ctx, []uuid.UUID{sa})
	if err != nil {
		t.Fatal(err)
	}
	if after[sa].Mode != "enforce" || after[sa].Level3 != "monitor" {
		t.Fatalf("撤掉池 2 后应按池 1 与全局的最低档生效：%+v", after[sa])
	}
	if after[sa].Revision <= a.Revision {
		t.Fatalf("撤覆盖后下发修订号也必须变大：%d → %d", a.Revision, after[sa].Revision)
	}

	// 把池 1 也撤掉：A 回到全局（enforce / L3 monitor），修订号仍继续变大
	if err := svc.DeleteDefenseGroupSettings(ctx, g1, "池 1 也不需要覆盖"); err != nil {
		t.Fatal(err)
	}
	global, err := svc.EffectiveDefenseSettings(ctx, []uuid.UUID{sa})
	if err != nil {
		t.Fatal(err)
	}
	if global[sa].Mode != "enforce" || global[sa].Level3 != "monitor" {
		t.Fatalf("撤掉全部覆盖后应回到全局：%+v", global[sa])
	}
	if global[sa].Revision <= after[sa].Revision {
		t.Fatalf("撤最后一个覆盖后下发修订号仍必须变大：%d → %d", after[sa].Revision, global[sa].Revision)
	}

	// 按服务器取有效开关（会话下发用）：撤掉覆盖后等于全局
	one, err := svc.DefenseSettingsFor(ctx, sa)
	if err != nil || one.Mode != "enforce" || one.Revision != global[sa].Revision {
		t.Fatalf("DefenseSettingsFor 应返回 A 的有效开关：%+v %v", one, err)
	}
	var ee *errs.Error
	if _, err := svc.DefenseSettingsFor(ctx, uuid.New()); !errors.As(err, &ee) || ee.Code != errs.NotFound {
		t.Fatalf("不存在的服务器应 404：%v", err)
	}
}

// 停用的池不能写覆盖；已停用的池上留着的历史覆盖照旧列出并标 Disabled。
func TestDefenseGroupSettingsPoolChecksPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	off, _ := seedDefensePool(t, ctx, e, "disabled")
	var ee *errs.Error
	_, err := svc.UpsertDefenseGroupSettings(ctx, DefenseGroupInput{PoolID: off, Mode: "monitor", Level2: "monitor", Level3: "monitor", Level4: "monitor", Level5: "monitor", Note: "试着写"})
	if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed || ee.Fields["pool_id"] == "" {
		t.Fatalf("停用的池应 422：%v", err)
	}
	// 直接写进库（模拟先有覆盖、后停用池），列表里应标出来
	live, _ := seedDefensePool(t, ctx, e, "active")
	putGroup(t, svc, ctx, live, "monitor", "先观察")
	if err := e.exec(ctx, `UPDATE node_pools SET status = 'disabled' WHERE id = ?`, live); err != nil {
		t.Fatal(err)
	}
	list, err := svc.DefenseGroupSettings(ctx)
	if err != nil || len(list) != 1 || !list[0].Disabled {
		t.Fatalf("停用池的历史覆盖应列出并标 Disabled：%+v %v", list, err)
	}
	// 取值与原因校验
	for name, in := range map[string]DefenseGroupInput{
		"坏取值":  {PoolID: live, Mode: "on", Level2: "monitor", Level3: "monitor", Level4: "monitor", Level5: "monitor", Note: "x"},
		"原因超长": {PoolID: live, Mode: "monitor", Level2: "monitor", Level3: "monitor", Level4: "monitor", Level5: "monitor", Note: strings.Repeat("改", 201)},
	} {
		if _, err := svc.UpsertDefenseGroupSettings(ctx, in); err == nil {
			t.Fatalf("%s 应被拒", name)
		}
	}
}

// 有池覆盖变动时全局行的 group_revision 加一：全局编辑页据此提示「有覆盖在用」。
func TestDefenseGroupRevisionBumpsOnGroupWritesPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	pool, _ := seedDefensePool(t, ctx, e, "active")
	base, err := svc.DefenseSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	putGroup(t, svc, ctx, pool, "monitor", "先观察")
	after, _ := svc.DefenseSettings(ctx)
	if after.GroupRevision != base.GroupRevision+1 {
		t.Fatalf("写覆盖应让 group_revision 加一：%d → %d", base.GroupRevision, after.GroupRevision)
	}
	if after.Revision <= base.Revision {
		t.Fatalf("写覆盖也要让全局的下发修订号前进（否则撤覆盖时有效修订号会倒退）：%d → %d", base.Revision, after.Revision)
	}
	if err := svc.DeleteDefenseGroupSettings(ctx, pool, "撤掉"); err != nil {
		t.Fatal(err)
	}
	gone, _ := svc.DefenseSettings(ctx)
	if gone.GroupRevision != after.GroupRevision+1 {
		t.Fatalf("撤覆盖也应让 group_revision 加一：%d → %d", after.GroupRevision, gone.GroupRevision)
	}
}
