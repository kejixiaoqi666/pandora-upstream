package service

// 伪装域名与私有 DoH 的 PG 集成测试。

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

func useCoverNodes(de *deliveryEnv) {
	de.nodes.mu.Lock()
	defer de.nodes.mu.Unlock()
	de.nodes.nodes = []render.Node{{
		Name: "香港 01", Type: "shadowsocks", Host: "203.0.113.10", Port: 8388,
		Config: map[string]any{"method": "aes-128-gcm"}, TrafficRate: 1,
	}}
	// 198.51.100.20 的伪装域名在表里，但这份订阅的线路里没有它：DoH 不能把它给出去
	de.nodes.covers = map[string]string{"203.0.113.10": "cdn.example.org", "198.51.100.20": "other.example.org",
		// 同一个伪装域名挂的 IPv6：AAAA 只回它；另一个域名的 IPv6 不在这份订阅线路里，不能出去
		"2001:db8::10": "cdn.example.org", "2001:db8::20": "other.example.org"}
}

func TestPullWritesCoverHostAndDoHURL(t *testing.T) {
	de, ctx, _, _, token := setupPull(t)
	useCoverNodes(de)
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	body := string(res.Body)
	if strings.Contains(body, "203.0.113.10") {
		t.Fatalf("订阅里不该出现真实入口 IP:\n%s", body)
	}
	if !strings.Contains(body, `server: "cdn.example.org"`) {
		t.Fatalf("节点 server 应是伪装域名:\n%s", body)
	}
	if !strings.Contains(body, "/"+testPrefix+"/"+token+`/dns-query"`) {
		t.Fatalf("应带这份订阅专属的 DoH 地址:\n%s", body)
	}
	// 这份订阅线路里没有的伪装域名不进 dns 段
	if strings.Contains(body, "other.example.org") {
		t.Fatalf("别的地址的伪装域名不该出现:\n%s", body)
	}
}

func TestPullWithoutCoversUnchanged(t *testing.T) {
	de, ctx, _, _, token := setupPull(t)
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	// 模板自带的公共 DNS 段（da3a6278）不算；没有伪装域名表时不该出现这份订阅专属的私有 DoH，也不该有 proxy-server-nameserver
	if strings.Contains(string(res.Body), "/"+testPrefix+"/"+token+"/dns-query") {
		t.Fatalf("没有伪装域名表时订阅不带私有 DoH:\n%s", res.Body)
	}
}

func TestResolveDoH(t *testing.T) {
	de, ctx, _, _, token := setupPull(t)
	useCoverNodes(de)
	ask := func(name string, typ dnsmessage.Type, prefix, tok string) ([]byte, error) {
		return de.svc.ResolveDoH(ctx, DoHRequest{Prefix: prefix, Token: tok, Msg: dnsQuery(t, name, typ)})
	}

	out, err := ask("cdn.example.org.", dnsmessage.TypeA, testPrefix, token)
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	h, ans := parseReply(t, out)
	if h.RCode != dnsmessage.RCodeSuccess || len(ans) != 1 {
		t.Fatalf("rcode=%v 答案=%d", h.RCode, len(ans))
	}
	if a := ans[0].Body.(*dnsmessage.AResource); netip.AddrFrom4(a.A) != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("地址不对: %v", a.A)
	}

	out, err = ask("cdn.example.org.", dnsmessage.TypeAAAA, testPrefix, token)
	if err != nil {
		t.Fatalf("AAAA 查询: %v", err)
	}
	if h, ans := parseReply(t, out); h.RCode != dnsmessage.RCodeSuccess || len(ans) != 1 {
		t.Fatalf("AAAA: rcode=%v 答案=%d", h.RCode, len(ans))
	} else if a := ans[0].Body.(*dnsmessage.AAAAResource); netip.AddrFrom16(a.AAAA) != netip.MustParseAddr("2001:db8::10") {
		t.Fatalf("AAAA 地址不对: %v", a.AAAA)
	}

	// 表里有、但不在这份订阅线路里的伪装域名：NXDOMAIN，不泄露别的入口地址
	out, err = ask("other.example.org.", dnsmessage.TypeA, testPrefix, token)
	if err != nil {
		t.Fatalf("查询: %v", err)
	}
	if h, ans := parseReply(t, out); h.RCode != dnsmessage.RCodeNameError || len(ans) != 0 {
		t.Fatalf("不在线路里的伪装域名应 NXDOMAIN: rcode=%v 答案=%d", h.RCode, len(ans))
	}

	// 认证不过一律 ErrPullDenied：令牌错、前缀错、令牌过短
	for name, c := range map[string]struct{ prefix, token string }{
		"令牌错": {testPrefix, strings.Repeat("a", len(token))},
		"前缀错": {"nope", token},
		"过短":  {testPrefix, "short"},
	} {
		if _, err := ask("cdn.example.org.", dnsmessage.TypeA, c.prefix, c.token); !errors.Is(err, ErrPullDenied) {
			t.Errorf("%s: err = %v，想要 ErrPullDenied", name, err)
		}
	}

	// 脏报文
	if _, err := de.svc.ResolveDoH(ctx, DoHRequest{Prefix: testPrefix, Token: token, Msg: []byte{1, 2, 3}}); !errors.Is(err, ErrBadDNS) {
		t.Fatalf("脏报文: err = %v", err)
	}
	if _, err := de.svc.ResolveDoH(ctx, DoHRequest{Prefix: testPrefix, Token: token}); !errors.Is(err, ErrBadDNS) {
		t.Fatalf("空报文: err = %v", err)
	}
}

// 私有 DoH 的拒绝缓存：回不来的拒绝（吊销过了宽限）记下后不再查库；能恢复的拒绝（主人停用）照常现查；订阅拉取不受影响。
func TestResolveDoHDeniedCache(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	useCoverNodes(de)
	ask := func() error {
		_, err := de.svc.ResolveDoH(ctx, DoHRequest{Prefix: testPrefix, Token: token, Msg: dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA)})
		return err
	}

	de.owners.set(user, "suspended")
	if err := ask(); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("主人停用应拒绝: %v", err)
	}
	de.owners.set(user, "active")
	if err := ask(); err != nil {
		t.Fatalf("主人恢复后应立即能用（停用不进缓存）: %v", err)
	}

	de.exec(t, ctx, `UPDATE subscription_credentials SET status = 'revoked', revoked_at = now(), revoked_reason = 'rotated' WHERE subscription_id = ?`, sub.ID)
	if err := ask(); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("吊销后应拒绝: %v", err)
	}
	// DoH 的认证失败行写 format='doh'，和订阅拉取的失败行（format 为空）分得开
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE subscription_id = ? AND result = ? AND format = ?`,
		sub.ID, FetchRevoked, string(FetchViaDoH)); n != 1 {
		t.Fatalf("吊销后的 DoH 拒绝应记一行 format=doh 的 revoked，得到 %d", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE subscription_id IS NULL AND result = ? AND format = ?`,
		FetchNotFound, string(FetchViaDoH)); n != 1 {
		t.Fatalf("主人停用时的 DoH 拒绝应记一行 format=doh 的 not_found，得到 %d", n)
	}
	// 只为证明第二次没查库：把凭据改回有效（产品里不会发生），缓存期内 DoH 仍拒绝，订阅拉取照常现查
	de.exec(t, ctx, `UPDATE subscription_credentials SET status = 'active', revoked_at = NULL, revoked_reason = NULL WHERE subscription_id = ?`, sub.ID)
	if err := ask(); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("缓存期内应直接拒绝: %v", err)
	}
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatalf("订阅拉取不走这份缓存: %v", err)
	}
	de.svc.dohDenied.store().Purge()
	if err := ask(); err != nil {
		t.Fatalf("缓存清掉后按库里现状回答: %v", err)
	}
}

func TestResolveDoHUnavailableWithoutNodes(t *testing.T) {
	de := newDeliveryEnv(t, false)
	if _, err := de.svc.ResolveDoH(de.txCtx(), DoHRequest{Prefix: testPrefix, Token: "x", Msg: []byte{1}}); !errors.Is(err, ErrDeliveryUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// sing-box 官方客户端拉取：出站写伪装域名并带 domain_resolver，dns 里多一个私有 DoH 服务器；
// 认不出内核的客户端（如 Hiddify）照旧拿真实地址。
func TestPullSingboxCoverHost(t *testing.T) {
	de, ctx, _, _, token := setupPull(t)
	useCoverNodes(de)
	official := pullCtx(ctx, "198.51.100.7", "SFA/1.14.2 (614; sing-box 1.14.2; language zh_CN)")
	res, err := pull(de, official, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	body := string(res.Body)
	for _, want := range []string{`"server": "cdn.example.org"`, `"domain_resolver"`, `"tag": "dns-cover"`, "/" + testPrefix + "/" + token + "/dns-query"} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺 %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "203.0.113.10") {
		t.Fatalf("订阅里不该出现真实入口 IP:\n%s", body)
	}

	hiddify := pullCtx(ctx, "198.51.100.7", "HiddifyNext/2.5.7 (windows) sing-box")
	res, err = pull(de, hiddify, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	if strings.Contains(string(res.Body), "cdn.example.org") || !strings.Contains(string(res.Body), "203.0.113.10") {
		t.Fatalf("认不出内核版本的客户端应拿真实地址:\n%s", res.Body)
	}
}
