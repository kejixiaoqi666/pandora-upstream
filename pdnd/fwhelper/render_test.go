package fwhelper

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const tbl = "inet pandora_defense"

var lineGrammar = []*regexp.Regexp{
	regexp.MustCompile(`^add table inet pandora_defense$`),
	regexp.MustCompile(`^delete table inet pandora_defense$`),
	regexp.MustCompile(`^add set inet pandora_defense served \{ type inet_service; \}$`),
	regexp.MustCompile(`^add set inet pandora_defense [a-z0-9_]+ \{ type (ipv4_addr|ipv6_addr); flags [a-z,]+; (timeout [0-9]+m; )?(size [0-9]+; )?\}$`),
	regexp.MustCompile(`^add counter inet pandora_defense [a-z_]+$`),
	regexp.MustCompile(`^add chain inet pandora_defense in \{ type filter hook prerouting priority -300; policy accept; \}$`),
	regexp.MustCompile(`^flush (chain|set) inet pandora_defense [a-z0-9_]+$`),
	regexp.MustCompile(`^add element inet pandora_defense (served|never4|never6|deny4|deny6) \{ [0-9a-f:./]+( timeout [0-9]+s)?(, [0-9a-f:./]+( timeout [0-9]+s)?)* \}$`),
	// 规则里只能出现这些字符：没有分号、引号、反引号、换行
	regexp.MustCompile(`^add rule inet pandora_defense in [A-Za-z0-9_@{}()|&=!<> :/.,-]+$`),
}

func assertGrammar(t *testing.T, script string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(script, "\n"), "\n") {
		ok := false
		for _, re := range lineGrammar {
			if re.MatchString(line) {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatalf("脚本里有不在固定语法里的行：%q", line)
		}
	}
}

func compileBase(t *testing.T, mod func(*Rules)) *Compiled {
	t.Helper()
	r := baseRules()
	if mod != nil {
		mod(&r)
	}
	c, err := r.Compile(testNow)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRenderDisabledDeletesTable(t *testing.T) {
	c := compileBase(t, func(r *Rules) { r.Enabled = false })
	want := "add table " + tbl + "\ndelete table " + tbl + "\n"
	if got := Render(c); got != want {
		t.Fatalf("关闭时只应建表再删表：%q", got)
	}
}

func TestRenderResetDeletesFirst(t *testing.T) {
	c := compileBase(t, nil)
	s := RenderReset(c)
	if !strings.HasPrefix(s, "add table "+tbl+"\ndelete table "+tbl+"\nadd table "+tbl+"\n") {
		t.Fatalf("重建应先删表：%q", s[:120])
	}
	assertGrammar(t, s)
}

func TestRenderEnforceScript(t *testing.T) {
	// 慢速的速率与突发取不同的值，才分得出写反了
	c := compileBase(t, func(r *Rules) { r.Scan.Drop, r.Scan.SlowPerMin, r.Scan.SlowBurst = true, 30, 25 })
	s := Render(c)
	assertGrammar(t, s)
	const v6 = "ip6 saddr & ffff:ffff:ffff:ffff::"
	for _, want := range []string{
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn " + v6 + " @scanners6 counter name scan_dropped drop\n",
		"add element " + tbl + " served { 443, 8443 }\n",
		"add element " + tbl + " never4 { 203.0.113.0/24 }\n",
		"add element " + tbl + " deny4 { 198.51.100.0/24 timeout 600s }\n",
		"add rule " + tbl + " in ip saddr @never4 accept\n",
		"add rule " + tbl + " in ip6 saddr @never6 accept\n",
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn ip saddr @deny4 counter name deny_dropped drop\n",
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn ip6 saddr @deny6 counter name deny_dropped drop\n",
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn ip saddr @scanners4 counter name scan_dropped drop\n",
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn tcp dport != @served add @fast4 { ip saddr limit rate over 10/second burst 20 packets } add @scanners4 { ip saddr timeout 600s } counter name scan_flagged drop\n",
		"add rule " + tbl + " in tcp flags & (syn|ack) == syn tcp dport != @served add @slow6 { " + v6 + " limit rate over 30/minute burst 25 packets } add @scanners6 { " + v6 + " timeout 600s } counter name scan_flagged drop\n",
		"add set " + tbl + " scanners4 { type ipv4_addr; flags dynamic,timeout; timeout 10m; size 65536; }\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("脚本里缺：%q", want)
		}
	}
	// 顺序：放行在丢弃之前，丢弃在检测之前；清空与重填在同一份脚本里
	order := []string{"flush chain", "@never4 accept", "@deny4 counter", "@scanners4 counter name scan_dropped", "add @fast4"}
	last := -1
	for _, frag := range order {
		i := strings.Index(s, frag)
		if i < 0 || i <= last {
			t.Fatalf("%q 的位置不对（%d，上一个 %d）", frag, i, last)
		}
		last = i
	}
}

func TestRenderMonitorMarksButDoesNotDrop(t *testing.T) {
	c := compileBase(t, nil) // DefaultScan 的 Drop 是 false
	s := Render(c)
	assertGrammar(t, s)
	if strings.Contains(s, "scan_dropped drop") {
		t.Error("monitor 不该有丢弃已标记来源的规则")
	}
	if !strings.Contains(s, "counter name scan_flagged\n") {
		t.Error("monitor 要标记")
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "scan_flagged") && strings.HasSuffix(line, "drop") {
			t.Errorf("monitor 标记规则不该带 drop：%s", line)
		}
	}
}

func TestRenderScanDisabledOmitsDetection(t *testing.T) {
	c := compileBase(t, func(r *Rules) { r.Scan.Enabled = false })
	s := Render(c)
	assertGrammar(t, s)
	if strings.Contains(s, "add @fast") || strings.Contains(s, "add @slow") || strings.Contains(s, "scan_dropped drop") {
		t.Error("没开扫描判定就不该有检测规则")
	}
	if !strings.Contains(s, "@deny4 counter name deny_dropped drop") {
		t.Error("deny 规则不依赖扫描判定")
	}
}

func TestRenderChunksLargeSets(t *testing.T) {
	c := compileBase(t, func(r *Rules) {
		r.Deny = nil
		for i := 0; i < 1200; i++ {
			r.Deny = append(r.Deny, Deny{Prefix: fmt.Sprintf("20.%d.%d.0/24", i/256, i%256), ExpiresUnix: exp(60)})
		}
	})
	s := Render(c)
	assertGrammar(t, s)
	if n := strings.Count(s, "add element "+tbl+" deny4"); n != 3 {
		t.Errorf("1200 个元素应分 3 行（每行至多 %d 个），得 %d", elemsPerLine, n)
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	r := baseRules()
	r.Deny = []Deny{{Prefix: "198.51.100.0/24", ExpiresUnix: exp(60)}, {Prefix: "192.0.2.0/24", ExpiresUnix: exp(60)}, {Prefix: "2001:db8::/32", ExpiresUnix: exp(60)}}
	a, _ := r.Compile(testNow)
	b, _ := r.Compile(testNow)
	if Render(a) != Render(b) {
		t.Fatal("同一份规则渲染结果应一致（状态里的摘要靠它判断是否变化）")
	}
}

// 无论文件里写什么，只要 Compile 通过，渲染出的每一行都在固定语法里：文件内容进不了 nft 语法。
func FuzzCompileRender(f *testing.F) {
	f.Add(mustJSONSeed(baseRules()))
	f.Add([]byte(`{"version":1,"enabled":true,"served_ports":[1],"scan":{"enabled":false},"never_block":["10.0.0.0/8"],"deny":[{"prefix":"2001::/16","ttl_sec":5}]}`))
	f.Add([]byte(`{"version":1,"enabled":true,"served_ports":[443],"never_block":["1.2.3.4/8\nflush ruleset"]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Parse(data)
		if err != nil {
			return
		}
		c, err := r.Compile(testNow)
		if err != nil {
			return
		}
		assertGrammar(t, Render(c))
	})
}

func mustJSONSeed(r Rules) []byte {
	data, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return data
}
