package service

// 站点级 DoH 密钥的 PG 集成测试：密钥通道不看订阅与套餐，只答伪装域名表全表。

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestDoHKeyLifecycleAndAnswers(t *testing.T) {
	de, ctx, _, _, subToken := setupPull(t)
	useCoverNodes(de)
	admin := adminCtx(ctx, uuid.Must(uuid.NewV7()))

	created, err := de.svc.AdminCreateDoHKey(admin, "借给合作站", "测试", 0)
	if err != nil {
		t.Fatalf("新建: %v", err)
	}
	if !strings.HasPrefix(created.Token, dohKeyTokenPrefix) || created.Key.LimitPerHour != DefaultDoHKeyLimitPerHour || !created.Key.Active {
		t.Fatalf("新建结果不对: %+v", created)
	}
	var stored int
	if err := de.row(ctx, `SELECT count(*) FROM subscription_doh_keys WHERE key_hash = sha256(?::bytea)`, created.Token).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("库里应只存哈希: n=%d err=%v", stored, err)
	}

	ask := func(prefix, tok, name string, typ dnsmessage.Type) ([]byte, error) {
		return de.svc.ResolveDoH(ctx, DoHRequest{Prefix: prefix, Token: tok, Msg: dnsQuery(t, name, typ)})
	}
	// 订阅线路里没有的 other.example.org 也答（站点级），v4 与 v6 都有
	out, err := ask(testPrefix, created.Token, "other.example.org.", dnsmessage.TypeA)
	if err != nil {
		t.Fatalf("密钥查询: %v", err)
	}
	if h, ans := parseReply(t, out); h.RCode != dnsmessage.RCodeSuccess || len(ans) != 1 ||
		netip.AddrFrom4(ans[0].Body.(*dnsmessage.AResource).A) != netip.MustParseAddr("198.51.100.20") {
		t.Fatalf("A 答案不对: %v %d", h.RCode, len(ans))
	}
	out, err = ask(testPrefix, created.Token, "other.example.org.", dnsmessage.TypeAAAA)
	if err != nil {
		t.Fatalf("AAAA 查询: %v", err)
	}
	if _, ans := parseReply(t, out); len(ans) != 1 || netip.AddrFrom16(ans[0].Body.(*dnsmessage.AAAAResource).AAAA) != netip.MustParseAddr("2001:db8::20") {
		t.Fatalf("AAAA 答案不对: %d", len(ans))
	}
	// 不在表里的名字：NXDOMAIN
	out, _ = ask(testPrefix, created.Token, "nope.example.org.", dnsmessage.TypeA)
	if h, _ := parseReply(t, out); h.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("未知名字应 NXDOMAIN: %v", h.RCode)
	}
	// 错前缀、错密钥、订阅令牌当密钥：都是 ErrPullDenied
	for name, tc := range map[string][2]string{
		"错前缀": {"ffffffffffff", created.Token}, "错密钥": {testPrefix, dohKeyTokenPrefix + strings.Repeat("A", 43)},
	} {
		if _, err := ask(tc[0], tc[1], "other.example.org.", dnsmessage.TypeA); !errors.Is(err, ErrPullDenied) {
			t.Fatalf("%s 应 ErrPullDenied: %v", name, err)
		}
	}
	// 订阅令牌通道不受影响：只答自己线路的伪装域名
	out, err = ask(testPrefix, subToken, "other.example.org.", dnsmessage.TypeA)
	if err != nil {
		t.Fatalf("订阅通道: %v", err)
	}
	if h, _ := parseReply(t, out); h.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("订阅通道不该答别条线路的域名: %v", h.RCode)
	}

	// 改限额 / 备注
	upd, err := de.svc.AdminUpdateDoHKey(admin, created.Key.ID, "新备注", 500)
	if err != nil || upd.LimitPerHour != 500 || upd.Note != "新备注" {
		t.Fatalf("改限额: %+v %v", upd, err)
	}
	if _, err := de.svc.AdminUpdateDoHKey(admin, created.Key.ID, "", 2000000); err == nil {
		t.Fatal("超上限应被拒")
	}

	// 吊销后立即 404，重复吊销不报错
	if err := de.svc.AdminRevokeDoHKey(admin, created.Key.ID, "测试"); err != nil {
		t.Fatalf("吊销: %v", err)
	}
	if _, err := ask(testPrefix, created.Token, "other.example.org.", dnsmessage.TypeA); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("吊销后应 ErrPullDenied: %v", err)
	}
	if err := de.svc.AdminRevokeDoHKey(admin, created.Key.ID, ""); err != nil {
		t.Fatalf("重复吊销: %v", err)
	}
	if _, err := de.svc.AdminUpdateDoHKey(admin, created.Key.ID, "", 100); err == nil {
		t.Fatal("已吊销的密钥不能改")
	}
	keys, err := de.svc.AdminDoHKeys(admin)
	if err != nil || len(keys) != 1 || keys[0].Active || keys[0].RevokedAt == nil {
		t.Fatalf("列表: %+v %v", keys, err)
	}
}

// 重名是库的唯一约束拒的：放在用例最后一步（失败语句会中止测试的整例事务）。
func TestDoHKeyDuplicateLabel(t *testing.T) {
	de, ctx, _, _, _ := setupPull(t)
	admin := adminCtx(ctx, uuid.Must(uuid.NewV7()))
	if _, err := de.svc.AdminCreateDoHKey(admin, "示例云", "", 0); err != nil {
		t.Fatalf("新建: %v", err)
	}
	_, err := de.svc.AdminCreateDoHKey(admin, "示例云", "", 0)
	var he *errs.Error
	if !errors.As(err, &he) || he.Code != errs.Conflict {
		t.Fatalf("同名应 409: %v", err)
	}
}

func TestDoHKeyAdminOnly(t *testing.T) {
	de, ctx, user, _, _ := setupPull(t)
	_, err := de.svc.AdminCreateDoHKey(userCtx(ctx, user), "x", "", 0)
	var he *errs.Error
	if !errors.As(err, &he) || he.Code != errs.Forbidden {
		t.Fatalf("普通用户应 403: %v", err)
	}
}
