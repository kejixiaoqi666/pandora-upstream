package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// switchAudit 是能按需失败的审计写入端（不落库，真提交的用例不往只追加的审计表里留行）。
type switchAudit struct{ err error }

func (a *switchAudit) Write(context.Context, auditsvc.Event) error { return a.err }

// 名单的增删与审计在同一个事务里：审计写不进去，名单不落库（加的不留、删的还在），进程内快照也不换。
// 要看回滚，所以跑在真提交的连接上（整例回滚事务里看不出来），用完把自己的那条名单删掉。
func TestRuleWritesRollBackWhenAuditFails(t *testing.T) {
	d := testkit.DB(t)
	r := repo.New(d)
	audit := &switchAudit{}
	svc := New(r, nil, nil)
	svc.audit = audit
	svc.UseTx(tx.NewManager(d))
	al := &fakeAlerter{}
	svc.UseAlerter(al)
	ctx := context.Background()
	// 每次跑用不同的地址：这张表是各用例共用的真库
	id := uuid.New()
	value := fmt.Sprintf("2001:db8:6:%x:%x::1", uint16(id[0])<<8|uint16(id[1]), uint16(id[2])<<8|uint16(id[3]))
	find := func() []Rule {
		t.Helper()
		ls, _, err := svc.ListRules(ctx, RuleFilter{Q: value, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return ls
	}
	t.Cleanup(func() {
		for _, x := range find() {
			if _, _, err := r.DeleteRule(context.Background(), x.ID); err != nil {
				t.Errorf("清理名单: %v", err)
			}
		}
	})
	in := AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Values: []string{value}, Reason: "证据见 https://example.com/s/tok-secret"}
	addr := netip.MustParseAddr(value)
	denied := func() bool { return svc.snap.Load().scopes[ScopeSubscription].ipDeny.has(addr) }

	boom := errors.New("audit down")
	audit.err = boom
	if _, err := svc.AddRules(ctx, in); !errors.Is(err, boom) {
		t.Fatalf("审计失败应原样报出，得 %v", err)
	}
	if ls := find(); len(ls) != 0 {
		t.Fatalf("审计没写成，名单不该落库：%+v", ls)
	}
	if denied() {
		t.Fatal("审计没写成，快照里不该有这条拦截")
	}
	if len(al.got) != 0 {
		t.Fatalf("没加成不该告警：%+v", al.got)
	}

	audit.err = nil
	if res, err := svc.AddRules(ctx, in); err != nil || res.Added != 1 {
		t.Fatalf("审计正常时应加上：%+v %v", res, err)
	}
	ls := find()
	if len(ls) != 1 || !denied() {
		t.Fatalf("应有一条且已生效：%+v", ls)
	}
	// 拦截名单新增条目要提醒管理员，带上加的值与溯源链接
	if len(al.got) != 1 || !strings.Contains(al.got[0].Detail, value) || al.got[0].Trace != "ip="+value {
		t.Fatalf("新增拦截应告警一次：%+v", al.got)
	}
	// 理由是自由文本、不脱敏，告警外发到管理员群，不能带；只指向审计
	if a := al.got[0]; strings.Contains(a.Detail+a.Advice, "tok-secret") || !strings.Contains(a.Advice, "见审计") {
		t.Fatalf("告警不应带理由、应指向审计：%+v", a)
	}

	audit.err = boom
	if err := svc.DeleteRule(ctx, ls[0].ID, ""); !errors.Is(err, boom) {
		t.Fatalf("审计失败应原样报出，得 %v", err)
	}
	if got := find(); len(got) != 1 || !denied() {
		t.Fatalf("审计没写成，名单不该被删，快照也不该变：%+v", got)
	}
}
