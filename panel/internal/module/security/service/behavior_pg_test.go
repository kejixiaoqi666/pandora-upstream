package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// 来源网络按 IP 末位给 AS：同一末位同一 AS，方便造「很多个不同网络」。
type asnByLastOctet struct{}

func (asnByLastOctet) ClassifySource(_ context.Context, a netip.Addr) ipintel.Class {
	b := a.As4()
	return ipintel.Class{Kind: ipintel.KindISP, Confidence: ipintel.ConfHigh, Country: "CN", ASN: uint32(64500 + int(b[3]))}
}

type fakeBehavior struct {
	rows  []FetchRow
	daily []DailyRow
	facts []AccountFact
	subs  []ResellerSubFact
}

func (f *fakeBehavior) FetchByRequestID(context.Context, string, int) ([]RequestFetch, error) {
	return nil, nil
}
func (f *fakeBehavior) FetchRows(context.Context, time.Time, int) ([]FetchRow, error) {
	return f.rows, nil
}
func (f *fakeBehavior) FetchDaily(context.Context, time.Time, time.Time) ([]DailyRow, error) {
	return f.daily, nil
}
func (f *fakeBehavior) AccountFacts(context.Context, time.Time) ([]AccountFact, error) {
	return f.facts, nil
}

func (f *fakeBehavior) ResellerSubFacts(context.Context, time.Time) ([]ResellerSubFact, error) {
	return f.subs, nil
}

type fakeDir struct{ emails map[uuid.UUID]string }

func (d fakeDir) Emails(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		out[id] = d.emails[id]
	}
	return out, nil
}

type fakeActions struct{ suspended, restored []uuid.UUID }

func (a *fakeActions) Suspend(_ context.Context, id uuid.UUID, _ string) error {
	a.suspended = append(a.suspended, id)
	return nil
}
func (a *fakeActions) Restore(_ context.Context, id uuid.UUID) error {
	a.restored = append(a.restored, id)
	return nil
}

type pgEnv struct {
	svc  *Service
	ctx  context.Context
	src  *fakeBehavior
	act  *fakeActions
	user func(email string) uuid.UUID
}

func newPGEnv(t *testing.T) *pgEnv {
	t.Helper()
	d := testkit.DB(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x05}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit, err := auditsvc.New(auditrepo.New(d), keys)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(repo.New(d), audit, nil)
	svc.UseTx(tx.NewManager(d))
	svc.UseIPClass(asnByLastOctet{})
	src, act, dir := &fakeBehavior{}, &fakeActions{}, fakeDir{emails: map[uuid.UUID]string{}}
	svc.UseBehavior(src, dir, act)
	svc.now = func() time.Time { return time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC) }

	var admin uuid.UUID
	ctx := testkit.TxCtx(t, d)
	ctx = reqid.With(ctx, reqid.New())
	ctx = reqmeta.With(ctx, reqmeta.Meta{IP: "203.0.113.42", UserAgent: "guard-pg-test/1.0"})
	mk := func(email string) uuid.UUID {
		var raw string
		if err := d.Conn(ctx).Raw("INSERT INTO users (email) VALUES (?) RETURNING id::text", email).Scan(&raw).Error; err != nil {
			t.Fatal(err)
		}
		id := uuid.MustParse(raw)
		dir.emails[id] = email
		return id
	}
	admin = mk("admin-guard@example.test")
	ctx = authn.With(ctx, authn.Principal{UserID: admin, SessionID: "s-admin", Audience: authn.AudienceAdmin})
	return &pgEnv{svc: svc, ctx: ctx, src: src, act: act, user: mk}
}

// leakyRows 造一个像被分享的账号：一天里从 9 个不同网络用脚本客户端拉。
func leakyRows(u uuid.UUID, now time.Time) []FetchRow {
	var rows []FetchRow
	for i := 0; i < 9; i++ {
		rows = append(rows, FetchRow{
			At: now.Add(-time.Duration(20-i) * time.Hour), IP: fmt.Sprintf("198.51.100.%d", 10+i),
			UserAgent: "curl/8.0", Family: "curl", Result: "ok", UserID: &u,
		})
	}
	return rows
}

func TestRunBehaviorStoresVerdictAndKeepsReviewAcrossRuns(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("leaky@example.test")
	e.src.rows = leakyRows(u, e.svc.clock())

	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	vs, total, err := e.svc.ListVerdicts(e.ctx, "", true, 50, 0)
	if err != nil || total < 1 {
		t.Fatalf("应有待处理的判定：%v %d", err, total)
	}
	var got *VerdictView
	for i := range vs {
		if vs[i].UserID == u {
			got = &vs[i]
		}
	}
	if got == nil || got.Verdict != VerdictWatch || got.Email != "leaky@example.test" {
		t.Fatalf("判定不对：%+v", got)
	}
	codes := map[string]bool{}
	for _, h := range got.Hits {
		codes[h.Code] = true
	}
	if !codes[RuleSharedToken] || !codes[RuleMultiNetwork] || !codes[RuleUAAnomaly] {
		t.Fatalf("应命中共享订阅、多网络、客户端异常：%v", codes)
	}
	firstSeen := got.Hits[0].Since
	// 行的物理位置：更新或删了重插都会换位置，没写过的行不变
	ctids := func() string {
		var out string
		if err := testkit.DB(t).Conn(e.ctx).Raw(`SELECT string_agg(rule_code || '@' || ctid::text, ',' ORDER BY rule_code) FROM guard_rule_hits WHERE user_id = ?`, u).Scan(&out).Error; err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := ctids()

	// 标误报：再跑一轮后标记还在，规则命中的首次出现时间不变，待处理里不再出现
	if err := e.svc.ReviewVerdict(e.ctx, u, CaseFalsePositive); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return time.Date(2026, 11, 3, 12, 10, 0, 0, time.UTC) }
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	// 命中没变的这一轮不写：原来每轮整批删了重插
	if after := ctids(); after != before {
		t.Fatalf("命中没变不该重写：%s → %s", before, after)
	}
	pending, _, _ := e.svc.ListVerdicts(e.ctx, "", true, 50, 0)
	for _, v := range pending {
		if v.UserID == u {
			t.Fatal("误报标记后不该再出现在待处理里")
		}
	}
	all, _, _ := e.svc.ListVerdicts(e.ctx, "", false, 50, 0)
	for _, v := range all {
		if v.UserID == u {
			if v.Review != CaseFalsePositive {
				t.Fatalf("复核标记应跨轮保留：%+v", v)
			}
			if !v.Hits[0].Since.Equal(firstSeen) {
				t.Fatalf("首次出现时间应保留：%v != %v", v.Hits[0].Since, firstSeen)
			}
		}
	}

	// 账号不再有可疑行为：判定和命中都被清掉
	e.src.rows = []FetchRow{{At: e.svc.clock(), IP: "198.51.100.200", UserAgent: "clash", Family: "clash", Result: "ok", UserID: &u}}
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	all, _, _ = e.svc.ListVerdicts(e.ctx, "", false, 50, 0)
	for _, v := range all {
		if v.UserID == u {
			t.Fatalf("行为恢复正常后判定应被清掉：%+v", v)
		}
	}
}

func TestCaseLifecycleSnapshotsAndConflicts(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("target@example.test")
	e.src.rows = leakyRows(u, e.svc.clock())
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}

	c, err := e.svc.OpenCase(e.ctx, u, "疑似共享", "先观察")
	if err != nil || c.Status != CaseOpen || c.Email != "target@example.test" {
		t.Fatalf("建案失败：%+v %v", c, err)
	}
	if _, err := e.svc.OpenCase(e.ctx, u, "重复", ""); !isCode(err, errs.Conflict) {
		t.Fatalf("同一账号已有进行中案件应回冲突：%v", err)
	}

	d, err := e.svc.GetCase(e.ctx, c.ID)
	if err != nil || len(d.Snapshots) != 1 || !d.Snapshots[0].Intact {
		t.Fatalf("建案应带一份完好的快照：%+v %v", d, err)
	}

	// 账号行为变了，再存一份快照，比较能看出差别
	e.svc.now = func() time.Time { return time.Date(2026, 11, 3, 13, 0, 0, 0, time.UTC) }
	e.src.rows = append(e.src.rows, FetchRow{At: e.svc.clock(), IP: "198.51.100.77", UserAgent: "curl/8.0", Family: "curl", Result: "ok", UserID: &u})
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.AddSnapshot(e.ctx, c.ID)
	if err != nil || !second.Intact || second.ID == d.Snapshots[0].ID {
		t.Fatalf("第二份快照：%+v %v", second, err)
	}
	diff, err := e.svc.CompareSnapshots(e.ctx, c.ID, d.Snapshots[0].ID, second.ID)
	if err != nil || len(diff.Changes) == 0 {
		t.Fatalf("两份快照之间应有差异：%+v %v", diff, err)
	}
	paths := map[string]bool{}
	for _, ch := range diff.Changes {
		paths[ch.Path] = true
	}
	if !paths["taken_at"] {
		t.Fatalf("差异里至少有取证时间：%v", paths)
	}

	// 旧 revision 改案件回冲突；新 revision 成功并同步复核标记
	note := "已联系用户"
	if _, err := e.svc.UpdateCase(e.ctx, c.ID, UpdateCaseInput{Revision: c.Revision + 5, Note: &note}); !isCode(err, errs.Conflict) {
		t.Fatalf("revision 对不上应回冲突：%v", err)
	}
	st := CaseConfirmed
	upd, err := e.svc.UpdateCase(e.ctx, c.ID, UpdateCaseInput{Revision: c.Revision, Note: &note, Status: &st})
	if err != nil || upd.Status != CaseConfirmed || upd.ClosedAt == nil || upd.Revision != c.Revision+1 {
		t.Fatalf("结案：%+v %v", upd, err)
	}
	all, _, _ := e.svc.ListVerdicts(e.ctx, "", false, 50, 0)
	reviewed := false
	for _, v := range all {
		if v.UserID == u && v.Review == CaseConfirmed {
			reviewed = true
		}
	}
	if !reviewed {
		t.Fatal("案件定性属实应同步成账号判定上的复核标记")
	}

	// 结案后可以再开新案件；案件里的停用与恢复走身份端口
	if _, err := e.svc.OpenCase(e.ctx, u, "第二次", ""); err != nil {
		t.Fatalf("结案后应能再开案：%v", err)
	}
	cases, total, _ := e.svc.ListCases(e.ctx, CaseOpen, &u, 10, 0)
	if total != 1 || len(cases) != 1 {
		t.Fatalf("进行中的案件应有 1 个：%d", total)
	}
	if err := e.svc.SuspendFromCase(e.ctx, cases[0].ID, "确认共享"); err != nil || len(e.act.suspended) != 1 || e.act.suspended[0] != u {
		t.Fatalf("停用应走身份端口：%v %v", err, e.act.suspended)
	}
	if err := e.svc.RestoreFromCase(e.ctx, cases[0].ID); err != nil || len(e.act.restored) != 1 {
		t.Fatalf("恢复应走身份端口：%v", err)
	}
}

func isCode(err error, code errs.Code) bool {
	var he *errs.Error
	return errors.As(err, &he) && he.Code == code
}

func TestPullDailyRollupAndHistory(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("daily@example.test")
	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	e.src.daily = []DailyRow{{UserID: u, Day: day, Pulls: 12, Failures: 1, IPs: 3}}
	if latest, err := e.svc.repo.LatestPullDay(e.ctx); err != nil || !latest.IsZero() {
		t.Fatalf("没汇总过时最晚日期应为零值：%v %v", latest, err)
	}
	if err := e.svc.RunPullDaily(e.ctx); err != nil {
		t.Fatal(err)
	}
	if latest, err := e.svc.repo.LatestPullDay(e.ctx); err != nil || !latest.Equal(day) {
		t.Fatalf("最晚日期=%v %v，应为 %v", latest, err, day)
	}
	// 重算同一天是覆盖，不是累加
	e.src.daily = []DailyRow{{UserID: u, Day: day, Pulls: 20, Failures: 2, IPs: 4}}
	if err := e.svc.RunPullDaily(e.ctx); err != nil {
		t.Fatal(err)
	}
	h, err := e.svc.PullHistory(e.ctx, u, 30)
	if err != nil || len(h) != 1 || h[0].Pulls != 20 || h[0].Day != "2026-11-02" {
		t.Fatalf("每日汇总：%+v %v", h, err)
	}
	if _, err := e.svc.PullHistory(e.ctx, u, 0); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("天数 0 应报校验错误：%v", err)
	}
}

func TestAttentionCountsPendingOnly(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("attn@example.test")
	e.src.rows = leakyRows(u, e.svc.clock())
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	before, err := e.svc.Attention(e.ctx)
	if err != nil || before.Watch+before.WouldBan < 1 {
		t.Fatalf("应有待处理的账号：%+v %v", before, err)
	}
	if err := e.svc.ReviewVerdict(e.ctx, u, CaseConfirmed); err != nil {
		t.Fatal(err)
	}
	after, _ := e.svc.Attention(e.ctx)
	if after.Watch+after.WouldBan != before.Watch+before.WouldBan-1 {
		t.Fatalf("复核过的不该再算待处理：%+v → %+v", before, after)
	}
}
