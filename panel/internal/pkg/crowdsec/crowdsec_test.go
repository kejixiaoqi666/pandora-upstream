package crowdsec

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

func dec(scope, value, typ, scenario, dur string) Decision {
	return Decision{Origin: "CAPI", Scenario: scenario, Scope: scope, Type: typ, Value: value, Duration: dur}
}

func TestMapLevelsAndPrefixes(t *testing.T) {
	cases := []struct {
		name  string
		d     Decision
		want  Grey
		skip  SkipReason
		level uint8
	}{
		{"ssh 爆破 ban → L2", dec("Ip", "198.51.100.7", "ban", "crowdsecurity/ssh-bf", "3h59m57.5s"), Grey{netip.MustParsePrefix("198.51.100.7/32"), 2, t0.Add(3*time.Hour + 59*time.Minute + 57*time.Second + 500*time.Millisecond)}, SkipNone, 2},
		{"端口扫描 ban → L3", dec("Ip", "198.51.100.8", "ban", "crowdsecurity/iptables-scan-multi_ports", "1h"), Grey{netip.MustParsePrefix("198.51.100.8/32"), 3, t0.Add(time.Hour)}, SkipNone, 3},
		{"http 探测 ban → L3", dec("Ip", "198.51.100.9", "ban", "crowdsecurity/http-probing", "1h"), Grey{netip.MustParsePrefix("198.51.100.9/32"), 3, t0.Add(time.Hour)}, SkipNone, 3},
		{"爬取 → L3", dec("Ip", "198.51.100.9", "ban", "crowdsecurity/http-crawl-non_statics", "1h"), Grey{netip.MustParsePrefix("198.51.100.9/32"), 3, t0.Add(time.Hour)}, SkipNone, 3},
		{"枚举 → L3", dec("Ip", "198.51.100.9", "ban", "x/user-enumeration", "1h"), Grey{netip.MustParsePrefix("198.51.100.9/32"), 3, t0.Add(time.Hour)}, SkipNone, 3},
		{"场景大小写不敏感", dec("Ip", "198.51.100.9", "BAN", "X/PortScan", "1h"), Grey{netip.MustParsePrefix("198.51.100.9/32"), 3, t0.Add(time.Hour)}, SkipNone, 3},
		{"captcha 即使场景像扫描也只是 L2", dec("Ip", "198.51.100.10", "captcha", "x/portscan", "1h"), Grey{netip.MustParsePrefix("198.51.100.10/32"), 2, t0.Add(time.Hour)}, SkipNone, 2},
		{"throttle → L2", dec("Ip", "198.51.100.11", "throttle", "x/y", "1h"), Grey{netip.MustParsePrefix("198.51.100.11/32"), 2, t0.Add(time.Hour)}, SkipNone, 2},
		{"未知类型 → L2", dec("Ip", "198.51.100.11", "weird", "x/scan", "1h"), Grey{netip.MustParsePrefix("198.51.100.11/32"), 2, t0.Add(time.Hour)}, SkipNone, 2},
		{"IPv6 单址", dec("ip", "2001:db8::1", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("2001:db8::1/128"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"IPv4 映射的 IPv6 单址按 IPv4", dec("ip", "::ffff:198.51.100.12", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("198.51.100.12/32"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"范围 /24", dec("Range", "198.51.100.0/24", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("198.51.100.0/24"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"范围主机位被抹掉", dec("range", "198.51.100.77/24", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("198.51.100.0/24"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"范围 /16 是下限", dec("range", "198.51.0.0/16", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("198.51.0.0/16"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"范围 /15 太宽", dec("range", "198.50.0.0/15", "ban", "x/y", "2h"), Grey{}, SkipTooWide, 0},
		{"IPv6 /32 是下限", dec("range", "2001:db8::/32", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("2001:db8::/32"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"IPv6 /31 太宽", dec("range", "2001:da8::/31", "ban", "x/y", "2h"), Grey{}, SkipTooWide, 0},
		{"国家范围忽略", dec("Country", "CN", "ban", "x/y", "2h"), Grey{}, SkipScope, 0},
		{"AS 范围忽略", dec("As", "AS4134", "ban", "x/y", "2h"), Grey{}, SkipScope, 0},
		{"空 scope 忽略", dec("", "198.51.100.1", "ban", "x/y", "2h"), Grey{}, SkipScope, 0},
		{"模拟的决定不执行", Decision{Scope: "Ip", Value: "198.51.100.1", Type: "ban", Duration: "2h", Simulated: true}, Grey{}, SkipSimulated, 0},
		{"坏地址", dec("Ip", "not-an-ip", "ban", "x/y", "2h"), Grey{}, SkipValue, 0},
		{"坏网段", dec("Range", "198.51.100.0/33", "ban", "x/y", "2h"), Grey{}, SkipValue, 0},
		{"范围里放单址", dec("Range", "198.51.100.1", "ban", "x/y", "2h"), Grey{}, SkipValue, 0},
		{"坏时长", dec("Ip", "198.51.100.1", "ban", "x/y", "soon"), Grey{}, SkipDuration, 0},
		{"空时长", dec("Ip", "198.51.100.1", "ban", "x/y", ""), Grey{}, SkipDuration, 0},
		{"负时长", dec("Ip", "198.51.100.1", "ban", "x/y", "-5m"), Grey{}, SkipExpired, 0},
		{"剩余 59 秒不值得下发", dec("Ip", "198.51.100.1", "ban", "x/y", "59s"), Grey{}, SkipExpired, 0},
		{"时长 24 小时是上限内", dec("Ip", "198.51.100.1", "ban", "x/y", "24h"), Grey{netip.MustParsePrefix("198.51.100.1/32"), 2, t0.Add(24 * time.Hour)}, SkipNone, 2},
		{"超过 24 小时按 24 小时截", dec("Ip", "198.51.100.1", "ban", "x/y", "8760h"), Grey{netip.MustParsePrefix("198.51.100.1/32"), 2, t0.Add(24 * time.Hour)}, SkipNone, 2},
		{"超过 24 小时 1 秒也按 24 小时截", dec("Ip", "198.51.100.1", "ban", "x/y", "24h0m1s"), Grey{netip.MustParsePrefix("198.51.100.1/32"), 2, t0.Add(24 * time.Hour)}, SkipNone, 2},
		{"4in6 /96 等于 IPv4 /0，太宽", dec("range", "::ffff:0.0.0.0/96", "ban", "x/y", "2h"), Grey{}, SkipTooWide, 0},
		{"4in6 范围按 IPv4 前缀长度", dec("range", "::ffff:198.51.100.0/120", "ban", "x/y", "2h"), Grey{netip.MustParsePrefix("198.51.100.0/24"), 2, t0.Add(2 * time.Hour)}, SkipNone, 2},
		{"4in6 范围比 IPv4 /16 还宽", dec("range", "::ffff:198.50.0.0/111", "ban", "x/y", "2h"), Grey{}, SkipTooWide, 0},
		{"4in6 范围没覆盖到 IPv4 部分", dec("range", "::ffff:198.51.0.0/95", "ban", "x/y", "2h"), Grey{}, SkipValue, 0},
		{"剩余 60 秒是下限", dec("Ip", "198.51.100.1", "ban", "x/y", "60s"), Grey{netip.MustParsePrefix("198.51.100.1/32"), 2, t0.Add(time.Minute)}, SkipNone, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, why := Map(tc.d, t0)
			if why != tc.skip {
				t.Fatalf("跳过原因 %q，期望 %q", why, tc.skip)
			}
			if why == SkipNone && g != tc.want {
				t.Fatalf("得 %+v，期望 %+v", g, tc.want)
			}
		})
	}
}

// 无论 LAPI 给什么：映射出的级别只会是 L2 或 L3，前缀不会比 IPv4 /16、IPv6 /32 更宽。这是「只降级、不封禁」的硬上限。
func TestMapNeverExceedsL3(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	types := []string{"ban", "captcha", "throttle", "BAN", "allow", "", "ban ", "unknown", "remediation"}
	scenarios := []string{"", "crowdsecurity/ssh-bf", "scan", "PROBE", "x/crawl", "enumeration", "ban", "L5", "permanent"}
	scopes := []string{"ip", "Ip", "IP", "range", "Range", "country", "as", ""}
	durs := []string{"1h", "24h", "8760h", "87600h", "10m", "59s", "1m", "999999h"}
	vals := []string{"198.51.100.1", "198.51.100.0/24", "198.51.0.0/16", "0.0.0.0/0", "::/0", "2001:db8::/32", "2001:db8::1", "10.0.0.0/8", "::ffff:1.2.3.4", "1.2.3.4/32", "garbage"}
	n := 0
	for i := 0; i < 20000; i++ {
		d := Decision{Type: types[rng.Intn(len(types))], Scenario: scenarios[rng.Intn(len(scenarios))], Scope: scopes[rng.Intn(len(scopes))],
			Duration: durs[rng.Intn(len(durs))], Value: vals[rng.Intn(len(vals))], Simulated: rng.Intn(10) == 0}
		g, why := Map(d, t0)
		if why != SkipNone {
			continue
		}
		n++
		if g.Level != LevelDegrade && g.Level != LevelTarpit {
			t.Fatalf("级别 %d 超出 L2/L3：%+v", g.Level, d)
		}
		if a := g.Prefix.Addr(); a.Is4() && g.Prefix.Bits() < 16 || a.Is6() && g.Prefix.Bits() < 32 {
			t.Fatalf("前缀 %s 过宽：%+v", g.Prefix, d)
		}
		if g.Prefix.Masked() != g.Prefix || g.Prefix.Addr().Is4In6() {
			t.Fatalf("前缀不规范 %s", g.Prefix)
		}
		if !g.Until.After(t0) || g.Until.Sub(t0) > MaxRemaining {
			t.Fatalf("到期时间不在 (0, 24h]：%+v", g)
		}
	}
	if n < 1000 {
		t.Fatalf("随机输入里能映射的太少（%d），测试没覆盖到东西", n)
	}
}

func TestStoreApplyAndActive(t *testing.T) {
	var s Store
	st := Stream{New: []Decision{
		dec("Ip", "198.51.100.1", "ban", "x/ssh-bf", "2h"),
		dec("Ip", "198.51.100.2", "ban", "x/portscan", "30s"), // 太短
		dec("Range", "203.0.113.0/24", "ban", "x/y", "3h"),
		dec("Country", "CN", "ban", "x/y", "3h"),
		dec("Ip", "bad", "ban", "x/y", "3h"),
	}}
	res := s.Apply(st, true, t0)
	if res.Added != 2 || res.Skipped[SkipExpired] != 1 || res.Skipped[SkipScope] != 1 || res.Skipped[SkipValue] != 1 {
		t.Fatalf("应用结果不对：%+v", res)
	}
	act := s.Active(t0)
	if len(act) != 2 || act[0].Prefix != netip.MustParsePrefix("198.51.100.1/32") || act[1].Prefix != netip.MustParsePrefix("203.0.113.0/24") {
		t.Fatalf("Active 不对：%+v", act)
	}
	// 增量：撤销一条、新增一条、覆盖一条
	res = s.Apply(Stream{
		Deleted: []Decision{dec("Ip", "198.51.100.1", "ban", "x/ssh-bf", "")},
		New:     []Decision{dec("Ip", "198.51.100.3", "ban", "x/portscan", "1h"), dec("Range", "203.0.113.0/24", "ban", "x/scan", "4h")},
	}, false, t0.Add(time.Minute))
	if res.Added != 2 || res.Removed != 1 {
		t.Fatalf("增量结果不对：%+v", res)
	}
	act = s.Active(t0.Add(time.Minute))
	if len(act) != 2 || act[0].Prefix != netip.MustParsePrefix("198.51.100.3/32") || act[0].Level != 3 || act[1].Level != 3 {
		t.Fatalf("增量之后不对：%+v", act)
	}
	// 同一条决定在同一次 stream 里先撤销再新增：新增生效
	res = s.Apply(Stream{Deleted: []Decision{dec("Ip", "198.51.100.3", "ban", "x/portscan", "")}, New: []Decision{dec("Ip", "198.51.100.3", "ban", "x/ssh-bf", "1h")}}, false, t0.Add(2*time.Minute))
	if act = s.Active(t0.Add(2 * time.Minute)); len(act) != 2 || act[0].Level != 2 {
		t.Fatalf("先删后加应以新增为准：%+v", act)
	}
	// 全量替换
	s.Apply(Stream{New: []Decision{dec("Ip", "192.0.2.1", "ban", "x/y", "1h")}}, true, t0.Add(3*time.Minute))
	if act = s.Active(t0.Add(3 * time.Minute)); len(act) != 1 || act[0].Prefix != netip.MustParsePrefix("192.0.2.1/32") {
		t.Fatalf("startup 应当整个替换：%+v", act)
	}
	// 到期
	if act = s.Active(t0.Add(3*time.Minute + 59*time.Minute + 30*time.Second)); len(act) != 0 {
		t.Fatalf("剩余不足 1 分钟应当不再出现：%+v", act)
	}
	if act = s.Active(t0.Add(3*time.Minute + 59*time.Minute)); len(act) != 1 {
		t.Fatalf("剩余恰好 1 分钟应当还在：%+v", act)
	}
	if st := s.Status(); st.Entries != 1 || !st.SyncedAt.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("状态不对：%+v", st)
	}
}

// 同前缀的多条决定合并：级别高的优先，同级取到期更晚的；输出按前缀排序。
func TestStoreActiveMergesSamePrefix(t *testing.T) {
	var s Store
	s.Apply(Stream{New: []Decision{
		dec("Ip", "198.51.100.1", "captcha", "x/y", "5h"),
		dec("Range", "198.51.100.1/32", "ban", "x/scan", "1h"),
		dec("Ip", "2001:db8::1", "ban", "x/y", "1h"),
		dec("Ip", "10.0.0.5", "ban", "x/y", "1h"),
	}}, true, t0)
	act := s.Active(t0)
	if len(act) != 3 {
		t.Fatalf("同前缀应合并：%+v", act)
	}
	if act[0].Prefix != netip.MustParsePrefix("10.0.0.5/32") || act[1].Prefix != netip.MustParsePrefix("198.51.100.1/32") || act[2].Prefix != netip.MustParsePrefix("2001:db8::1/128") {
		t.Fatalf("应按地址排序：%+v", act)
	}
	if act[1].Level != 3 || !act[1].Until.Equal(t0.Add(time.Hour)) {
		t.Fatalf("同前缀应留级别高的：%+v", act[1])
	}
	// 同地址、不同前缀长度：短的在前
	var s3 Store
	s3.Apply(Stream{New: []Decision{dec("Range", "198.51.0.0/24", "ban", "x/y", "1h"), dec("Range", "198.51.0.0/16", "ban", "x/y", "1h")}}, true, t0)
	if a := s3.Active(t0); len(a) != 2 || a[0].Prefix.Bits() != 16 || a[1].Prefix.Bits() != 24 {
		t.Fatalf("同地址应按前缀长度从短到长：%+v", a)
	}
	var s2 Store
	s2.Apply(Stream{New: []Decision{dec("Ip", "198.51.100.1", "ban", "x/y", "1h"), dec("Range", "198.51.100.1/32", "ban", "x/z", "3h")}}, true, t0)
	if a := s2.Active(t0); len(a) != 1 || !a[0].Until.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("同级应留到期更晚的：%+v", a)
	}
}

func TestStoreCapacity(t *testing.T) {
	var s Store
	var st Stream
	for i := 0; i < MaxStoredGrey+50; i++ {
		st.New = append(st.New, dec("Ip", fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255), "ban", "x/y", "1h"))
	}
	res := s.Apply(st, true, t0)
	if res.Added != MaxStoredGrey || res.Dropped != 50 {
		t.Fatalf("容量上限没守住：%+v", res)
	}
	// 已有的条目可以更新，不受容量挡
	res = s.Apply(Stream{New: []Decision{dec("Ip", "10.0.0.0", "ban", "x/scan", "2h")}}, false, t0)
	if res.Added != 1 || res.Dropped != 0 {
		t.Fatalf("已有条目的更新不该被容量挡：%+v", res)
	}
	if got := s.Status(); got.Entries != MaxStoredGrey || got.Dropped != 50 {
		t.Fatalf("状态不对：%+v", got)
	}
	// 撤销腾出位置后新增可以进
	s.Apply(Stream{Deleted: []Decision{dec("Ip", "10.0.0.1", "", "", "")}}, false, t0)
	if res = s.Apply(Stream{New: []Decision{dec("Ip", "172.31.0.1", "ban", "x/y", "1h")}}, false, t0); res.Added != 1 {
		t.Fatalf("腾出位置后应能新增：%+v", res)
	}
}

func lapi(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/", "k-secret-123", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestClientStream(t *testing.T) {
	var gotPath, gotQuery, gotKey, gotUA string
	c, _ := lapi(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotKey, gotUA = r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Api-Key"), r.Header.Get("User-Agent")
		fmt.Fprint(w, `{"new":[{"duration":"3h","origin":"CAPI","scenario":"crowdsecurity/ssh-bf","scope":"Ip","type":"ban","value":"198.51.100.1","id":5,"extra":1}],"deleted":null}`)
	})
	st, err := c.Stream(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/decisions/stream" || !strings.Contains(gotQuery, "startup=true") || !strings.Contains(gotQuery, "scopes=ip%2Crange") || gotKey != "k-secret-123" || gotUA == "" {
		t.Fatalf("请求不对：%s ? %s key=%q ua=%q", gotPath, gotQuery, gotKey, gotUA)
	}
	if len(st.New) != 1 || st.New[0].Value != "198.51.100.1" || st.New[0].Duration != "3h" || len(st.Deleted) != 0 {
		t.Fatalf("解析不对：%+v", st)
	}
	if _, err = c.Stream(context.Background(), false); err != nil || !strings.Contains(gotQuery, "startup=false") {
		t.Fatalf("增量请求：%v %s", err, gotQuery)
	}
}

func TestClientErrorsDoNotLeakKey(t *testing.T) {
	c, srv := lapi(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden k-secret-123", http.StatusForbidden)
	})
	_, err := c.Stream(context.Background(), true)
	if err == nil || strings.Contains(err.Error(), "k-secret-123") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("错误应带状态码且不含密钥：%v", err)
	}
	srv.Close()
	_, err = c.Stream(context.Background(), true)
	if err == nil || strings.Contains(err.Error(), "k-secret-123") {
		t.Fatalf("连接失败的错误不该含密钥：%v", err)
	}
	// 路径里带密钥的地址在底层错误里会出现：scrub 兜底
	if got := scrub(fmt.Errorf("dial http://h/k-secret-123/x"), "k-secret-123"); strings.Contains(got, "k-secret-123") {
		t.Fatalf("scrub 没去掉密钥：%s", got)
	}
}

func TestClientRejectsBadResponses(t *testing.T) {
	cases := map[string]string{
		"不是 JSON": `<html>`,
		"顶层是数组":   `[]`,
		"字段类型不对":  `{"new":"x"}`,
		"决定条数超限":  `{"new":[` + strings.Repeat(`{},`, MaxStreamItems) + `{}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := lapi(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
			if _, err := c.Stream(context.Background(), true); err == nil {
				t.Fatal("应当拒绝")
			}
		})
	}
	// 超过字节上限
	c, _ := lapi(t, func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat(" ", 1<<20))
		for i := int64(0); i <= MaxBodyBytes>>20; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	if _, err := c.Stream(context.Background(), true); err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("超大响应应当拒绝：%v", err)
	}
}

// 上限的边界：恰好等于上限的响应与条数被接受，多一个被拒绝；条数把新增与撤销加在一起算。
func TestClientLimitBoundaries(t *testing.T) {
	serve := func(body string) error {
		c, _ := lapi(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		_, err := c.Stream(context.Background(), true)
		return err
	}
	items := func(n int) string { return strings.TrimSuffix(strings.Repeat(`{},`, n), ",") }
	if err := serve(`{"new":[` + items(MaxStreamItems) + `]}`); err != nil {
		t.Fatalf("恰好 %d 条应接受：%v", MaxStreamItems, err)
	}
	if err := serve(`{"new":[` + items(MaxStreamItems+1) + `]}`); err == nil {
		t.Fatal("多一条应拒绝")
	}
	if err := serve(`{"new":[` + items(MaxStreamItems/2) + `],"deleted":[` + items(MaxStreamItems/2+1) + `]}`); err == nil {
		t.Fatal("新增与撤销合起来超限应拒绝")
	}
	if err := serve(`{"new":[` + items(1) + `],"deleted":[` + items(MaxStreamItems-1) + `]}`); err != nil {
		t.Fatalf("新增与撤销合起来恰好等于上限应接受：%v", err)
	}

	padded := func(n int64) string {
		const head = `{"new":[]}`
		return head + strings.Repeat(" ", int(n)-len(head))
	}
	if err := serve(padded(MaxBodyBytes)); err != nil {
		t.Fatalf("恰好 %d 字节应接受：%v", MaxBodyBytes, err)
	}
	if err := serve(padded(MaxBodyBytes + 1)); err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("多一个字节应拒绝：%v", err)
	}
}

func TestClientContextCancel(t *testing.T) {
	c, _ := lapi(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Stream(ctx, true); err == nil {
		t.Fatal("上下文超时应当报错")
	}
}

func TestNewValidation(t *testing.T) {
	good := []string{"http://127.0.0.1:8080", "https://lapi.example.com/", "http://lapi:8080/crowdsec/"}
	for _, u := range good {
		if _, err := New(u, "key", nil); err != nil {
			t.Errorf("%s 应当合法：%v", u, err)
		}
	}
	bad := []string{"", "ftp://x", "lapi:8080", "http://", "http://u:p@host", "http://host?x=1", "http://host#f", "//host", "http://host:8080/a b"}
	for _, u := range bad {
		if _, err := New(u, "key", nil); err == nil {
			t.Errorf("%q 应当拒绝", u)
		}
	}
	for _, k := range []string{"", "a b", "a\nb", "a\x00b", strings.Repeat("k", 257)} {
		if _, err := New("http://h", k, nil); err == nil {
			t.Errorf("密钥 %q 应当拒绝", k)
		}
	}
	if _, err := New("  http://127.0.0.1:8080\n", "key", nil); err != nil {
		t.Errorf("地址两端的空白应当去掉：%v", err)
	}
	c, _ := New("http://h:1/base///", "k", nil)
	if c.base.Path != "/base" {
		t.Errorf("路径末尾的斜杠应当去掉：%q", c.base.Path)
	}
}
