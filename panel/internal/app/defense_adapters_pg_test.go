package app

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 防御画像的面板佐证：用真实审计服务写事件，确认适配器只按用户身份统计不同账号数，
// 管理员的操作与匿名事件不算，IPv4 与 IPv4 映射写法同一个键，窗口外与没出现过的 IP 不在结果里。
func TestDefenseLoginsAccountsByIPPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := reqid.With(testkit.TxCtx(t, d), reqid.New())
	master := make([]byte, 32)
	for i := range master {
		master[i] = 0x07
	}
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(master))
	if err != nil {
		t.Fatal(err)
	}
	a, err := auditsvc.New(auditrepo.New(d), keys)
	if err != nil {
		t.Fatal(err)
	}
	newUser := func(tag string) uuid.UUID {
		var id uuid.UUID
		if err := d.Conn(ctx).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, tag+"-"+uuid.NewString()[:8]+"@example.test").Row().Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	emit := func(ip string, user uuid.UUID, aud string) {
		t.Helper()
		c := reqmeta.With(ctx, reqmeta.Meta{IP: ip})
		if user != uuid.Nil {
			c = authn.With(c, authn.Principal{UserID: user, Audience: aud})
		}
		if err := a.Write(c, auditsvc.Event{Action: "user.login", Outcome: "success"}); err != nil {
			t.Fatal(err)
		}
	}
	u1, u2, admin := newUser("u1"), newUser("u2"), newUser("adm")
	emit("203.0.113.10", u1, authn.AudiencePublic)
	emit("203.0.113.10", u1, authn.AudiencePublic) // 同一账号重复不多算
	emit("203.0.113.10", u2, authn.AudiencePublic)
	emit("203.0.113.20", admin, authn.AudienceAdmin) // 管理员不算
	emit("203.0.113.30", uuid.Nil, "")               // 匿名不算

	got, err := defenseLogins{a: a}.AccountsByIP(ctx, []string{"203.0.113.10", "203.0.113.20", "203.0.113.30", "203.0.113.40", "::ffff:203.0.113.10"}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got["203.0.113.10"] != 2 {
		t.Fatalf("两个不同账号：%v", got)
	}
	for _, ip := range []string{"203.0.113.20", "203.0.113.30", "203.0.113.40"} {
		if _, ok := got[ip]; ok {
			t.Fatalf("%s 不该有佐证：%v", ip, got)
		}
	}
	// 窗口放在事件之后：什么都没有
	empty, err := defenseLogins{a: a}.AccountsByIP(context.Background(), []string{"203.0.113.10"}, time.Now().Add(time.Hour))
	if err != nil || len(empty) != 0 {
		t.Fatalf("窗口外应为空：%v %v", empty, err)
	}
}
