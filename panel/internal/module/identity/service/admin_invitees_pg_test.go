package service

import (
	"fmt"
	"testing"
)

// 下线名单：只含生效的邀请关系（后台改过邀请人的以最新为准）、绑定时间新的在前、翻页与总数一致。
func TestPGUserInvitees(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	boss := e.mkUser(t, ctx, uniqEmail(t, tag+"-boss"), "Passw0rdLong1")
	other := e.mkUser(t, ctx, uniqEmail(t, tag+"-other"), "Passw0rdLong1")
	var kids []User
	for i := 0; i < 3; i++ {
		kids = append(kids, e.mkUser(t, ctx, uniqEmail(t, fmt.Sprintf("%s-kid%d", tag, i)), "Passw0rdLong1"))
	}
	reason := "pg 下线名单用例设置邀请人"
	for _, k := range kids {
		if err := e.svc.AdminSetReferrer(actx, k.ID, &boss.ID, reason); err != nil {
			t.Fatal(err)
		}
	}
	// referrals 是只追加表，绑定时间改不了；同一事务里绑定时间相同，次序靠 id（uuidv7，先建的小）兜底：新的在前 = kid2、kid1、kid0
	// kid1 之后被后台改成别人邀请：不再出现在 boss 名下，改出现在 other 名下
	if err := e.svc.AdminSetReferrer(actx, kids[1].ID, &other.ID, reason); err != nil {
		t.Fatal(err)
	}

	rows, total, err := e.svc.UserInvitees(ctx, boss.ID, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 || rows[0].ID != kids[2].ID || rows[1].ID != kids[0].ID {
		t.Fatalf("boss 名下应是 kid2、kid0（新的在前），总数 2：total=%d rows=%+v", total, rows)
	}
	if rows[0].Email == "" || rows[0].Status == "" || rows[0].BoundAt.IsZero() {
		t.Fatalf("行信息不全：%+v", rows[0])
	}
	if rows, total, err = e.svc.UserInvitees(ctx, boss.ID, 1, 1); err != nil || total != 2 || len(rows) != 1 || rows[0].ID != kids[0].ID {
		t.Fatalf("第二页应是 kid0：total=%d rows=%+v err=%v", total, rows, err)
	}
	if rows, total, err = e.svc.UserInvitees(ctx, boss.ID, 20, 50); err != nil || total != 2 || len(rows) != 0 {
		t.Fatalf("越界页应为空但总数不变：total=%d rows=%+v err=%v", total, rows, err)
	}
	if rows, total, err = e.svc.UserInvitees(ctx, other.ID, 20, 0); err != nil || total != 1 || rows[0].ID != kids[1].ID {
		t.Fatalf("other 名下应只有 kid1：total=%d rows=%+v err=%v", total, rows, err)
	}
	if rows, total, err = e.svc.UserInvitees(ctx, kids[0].ID, 20, 0); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("没邀请过的人应是空名单：total=%d rows=%+v err=%v", total, rows, err)
	}
}
