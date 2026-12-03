package ipintel

import (
	"errors"
	"fmt"
	"math/rand"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parseList(t *testing.T, s string) []netip.Prefix {
	t.Helper()
	ps, err := ParsePrefixList(strings.NewReader(s), DefaultListLimits)
	if err != nil {
		t.Fatalf("应能解析：%v\n%s", err, s)
	}
	return ps
}

func strs(ps []netip.Prefix) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return strings.Join(out, " ")
}

func TestParsePrefixListFormats(t *testing.T) {
	got := parseList(t, "# Tor exit list\n\n  203.0.113.7  \n198.51.100.0/24\n2001:db8:1::5\n2001:db8::/32 # comment\n::ffff:192.0.2.9\n192.0.2.77\t# tab comment\n203.0.113.99/24\n192.0.2.5#glued comment\n::ffff:198.18.4.0/120\n")
	want := "203.0.113.7/32 198.51.100.0/24 2001:db8:1::5/128 2001:db8::/32 192.0.2.9/32 192.0.2.77/32 203.0.113.0/24 192.0.2.5/32 198.18.4.0/24"
	if strs(got) != want {
		t.Fatalf("got  %s\nwant %s", strs(got), want)
	}
}

func TestParsePrefixListRejects(t *testing.T) {
	cases := map[string]string{
		"空":          "",
		"只有注释":       "# nothing\n\n",
		"坏地址":        "203.0.113.7\nnot-an-ip\n",
		"坏网段":        "203.0.113.0/33\n",
		"全网":         "0.0.0.0/0\n",
		"比 /8 宽":     "10.0.0.0/7\n",
		"v6 比 /16 宽": "2000::/15\n",
		"4in6 全网":    "::ffff:0.0.0.0/96\n",
		"4in6 过宽":    "::ffff:0.0.0.0/95\n",
	}
	for name, in := range cases {
		if _, err := ParsePrefixList(strings.NewReader(in), DefaultListLimits); !errors.Is(err, ErrBadData) {
			t.Errorf("%s：应拒绝，得 %v", name, err)
		}
	}
	if _, err := ParsePrefixList(strings.NewReader("10.0.0.0/8\n2000::/16\n"), DefaultListLimits); err != nil {
		t.Errorf("刚好 /8 与 /16 应接受：%v", err)
	}
	if _, err := ParsePrefixList(strings.NewReader("1.1.1.1\n2.2.2.2\n3.3.3.3\n"), ListLimits{MaxEntries: 2, MaxLineBytes: 512}); !errors.Is(err, ErrBadData) {
		t.Errorf("超过条目上限应拒绝：%v", err)
	}
	if _, err := ParsePrefixList(strings.NewReader("1.1.1.1\n2.2.2.2\n"), ListLimits{MaxEntries: 2, MaxLineBytes: 512}); err != nil {
		t.Errorf("恰好等于上限应接受：%v", err)
	}
	if _, err := ParsePrefixList(strings.NewReader(strings.Repeat("1", 600)+"\n"), DefaultListLimits); !errors.Is(err, ErrBadData) {
		t.Errorf("超长行应拒绝：%v", err)
	}
}

const awsFixture = `{"syncToken":"1","createDate":"2026-10-30-20-47-05","prefixes":[
 {"ip_prefix":"3.4.12.4/32","region":"eu-west-1","service":"AMAZON","network_border_group":"eu-west-1"},
 {"ip_prefix":"52.95.0.0/16","region":"us-east-1","service":"EC2","network_border_group":"us-east-1"}],
 "ipv6_prefixes":[{"ipv6_prefix":"2600:1f00::/24","region":"us-east-1","service":"AMAZON","network_border_group":"us-east-1"}]}`

const gcpFixture = `{"syncToken":"1","creationTime":"2026-10-30T13:08:23","prefixes":[
 {"ipv4Prefix":"34.1.208.0/20","service":"Google Cloud","scope":"africa-south1"},
 {"ipv6Prefix":"2600:1900::/35","service":"Google Cloud","scope":"us-central1"}]}`

func TestParseCloudRanges(t *testing.T) {
	aws, err := ParseAWSRanges(strings.NewReader(awsFixture), DefaultListLimits)
	if err != nil || strs(aws) != "3.4.12.4/32 52.95.0.0/16 2600:1f00::/24" {
		t.Fatalf("aws: %v %v", aws, err)
	}
	gcp, err := ParseGCPRanges(strings.NewReader(gcpFixture), DefaultListLimits)
	if err != nil || strs(gcp) != "34.1.208.0/20 2600:1900::/35" {
		t.Fatalf("gcp: %v %v", gcp, err)
	}
	bad := map[string]string{
		"不是 JSON":    "<html>",
		"空 JSON":     "{}",
		"空数组":        `{"prefixes":[]}`,
		"坏网段":        `{"prefixes":[{"ip_prefix":"300.0.0.0/8"}]}`,
		"全网":         `{"prefixes":[{"ip_prefix":"0.0.0.0/0"}]}`,
		"v6 全网":      `{"ipv6_prefixes":[{"ipv6_prefix":"::/0"}]}`,
		"缺前缀字段":      `{"prefixes":[{"region":"x"}]}`,
		"一条好一条坏":     `{"prefixes":[{"ip_prefix":"3.0.0.0/15"},{"ip_prefix":"nope"}]}`,
		"v6 比 /16 宽": `{"ipv6_prefixes":[{"ipv6_prefix":"2000::/8"}]}`,
	}
	for name, in := range bad {
		if _, err := ParseAWSRanges(strings.NewReader(in), DefaultListLimits); !errors.Is(err, ErrBadData) {
			t.Errorf("aws %s：应拒绝，得 %v", name, err)
		}
	}
	for name, in := range map[string]string{
		"不是 JSON": "nope", "空": `{"prefixes":[]}`, "两个字段都没有": `{"prefixes":[{"service":"x"}]}`,
		"全网": `{"prefixes":[{"ipv4Prefix":"0.0.0.0/0"}]}`, "坏网段": `{"prefixes":[{"ipv4Prefix":"x"}]}`,
		"一条好一条缺字段": `{"prefixes":[{"ipv4Prefix":"34.1.208.0/20"},{"service":"x"}]}`,
	} {
		if _, err := ParseGCPRanges(strings.NewReader(in), DefaultListLimits); !errors.Is(err, ErrBadData) {
			t.Errorf("gcp %s：应拒绝，得 %v", name, err)
		}
	}
	if _, err := ParseAWSRanges(strings.NewReader(awsFixture), ListLimits{MaxEntries: 2}); !errors.Is(err, ErrBadData) {
		t.Errorf("aws 超过条目上限应拒绝：%v", err)
	}
	if _, err := ParseAWSRanges(strings.NewReader(awsFixture), ListLimits{MaxEntries: 3}); err != nil {
		t.Errorf("aws 恰好等于上限应接受：%v", err)
	}
}

func TestPrefixSetContainsBoundaries(t *testing.T) {
	s := NewPrefixSet(parseList(t, "10.0.0.0/24\n10.0.1.0/24\n10.0.3.5\n2001:db8::/32\n"))
	for ip, want := range map[string]bool{
		"9.255.255.255": false, "10.0.0.0": true, "10.0.0.255": true, "10.0.1.0": true, "10.0.1.255": true, "10.0.2.0": false,
		"10.0.3.4": false, "10.0.3.5": true, "10.0.3.6": false, "::ffff:10.0.0.9": true,
		"2001:db7:ffff:ffff:ffff:ffff:ffff:ffff": false, "2001:db8::": true, "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff": true, "2001:db9::": false,
	} {
		if got := s.Contains(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s：得 %v，应为 %v", ip, got, want)
		}
	}
	var nilSet *PrefixSet
	if nilSet.Contains(netip.MustParseAddr("10.0.0.1")) || NewPrefixSet(nil).Contains(netip.MustParseAddr("10.0.0.1")) {
		t.Error("空集合什么都不包含")
	}
	if s.Contains(netip.Addr{}) {
		t.Error("无效地址不在集合里")
	}
	st := s.Stats()
	if st.Rows4 != 2 || st.Rows6 != 1 || st.Addrs4 != 512+1 {
		t.Errorf("相邻的两个 /24 合并成一个区间：%+v", st)
	}
}

// 在 10.7.0.0/20 与 2001:db8:7::/48 里随机造前缀，逐地址对照朴素实现；Encode 再解析必须得到同一个集合。
func TestPrefixSetMatchesNaiveAndRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for round := 0; round < 60; round++ {
		var ps []netip.Prefix
		for i := rng.Intn(12) + 1; i > 0; i-- {
			if rng.Intn(3) == 0 {
				a := netip.MustParseAddr(fmt.Sprintf("2001:db8:7::%x", rng.Intn(4096)))
				ps = append(ps, netip.PrefixFrom(a, 128-rng.Intn(9)).Masked())
			} else {
				a := netip.AddrFrom4([4]byte{10, 7, byte(rng.Intn(16)), byte(rng.Intn(256))})
				ps = append(ps, netip.PrefixFrom(a, 32-rng.Intn(9)).Masked())
			}
		}
		set := NewPrefixSet(ps)
		back, err := ParsePrefixList(strings.NewReader(string(set.Encode())), DefaultListLimits)
		if err != nil {
			t.Fatalf("Encode 的输出应能读回：%v\n%s", err, set.Encode())
		}
		again := NewPrefixSet(back)
		naive := func(a netip.Addr) bool {
			for _, p := range ps {
				if p.Contains(a) {
					return true
				}
			}
			return false
		}
		check := func(a netip.Addr) {
			want := naive(a)
			if set.Contains(a) != want || again.Contains(a) != want {
				t.Fatalf("round %d：%s 应为 %v（集合 %v，读回 %v）\n%s", round, a, want, set.Contains(a), again.Contains(a), strs(ps))
			}
		}
		for h := 0; h < 16*256; h++ {
			check(netip.AddrFrom4([4]byte{10, 7, byte(h >> 8), byte(h)}))
		}
		check(netip.MustParseAddr("10.6.255.255"))
		check(netip.MustParseAddr("10.7.16.0"))
		for h := 0; h < 4096+8; h++ {
			check(netip.MustParseAddr(fmt.Sprintf("2001:db8:7::%x", h)))
		}
		if set.Stats() != again.Stats() {
			t.Fatalf("读回后规模应一致：%+v %+v", set.Stats(), again.Stats())
		}
	}
	if got := string(NewPrefixSet(parseList(t, "10.0.0.0/25\n10.0.0.128/25\n")).Encode()); got != "10.0.0.0/24\n" {
		t.Fatalf("相邻前缀应合并成最简 CIDR：%q", got)
	}
}

func TestCheckListReplace(t *testing.T) {
	cases := []struct {
		name       string
		prev, next Stats
		min        int
		shrink     float64
		bad        bool
	}{
		{"第一次、够大", Stats{}, Stats{Rows4: 80, Rows6: 20}, 100, 0.3, false},
		{"第一次、恰好等于下限", Stats{}, Stats{Rows4: 100}, 100, 0.3, false},
		{"第一次、少一条", Stats{}, Stats{Rows4: 99}, 100, 0.3, true},
		{"v4 与 v6 合计才够下限", Stats{}, Stats{Rows4: 60, Rows6: 40}, 100, 0.3, false},
		{"缩水恰好 30%", Stats{Rows4: 100}, Stats{Rows4: 70}, 10, 0.3, false},
		{"缩水超过 30%", Stats{Rows4: 100}, Stats{Rows4: 69}, 10, 0.3, true},
		{"v6 掉了也算合计", Stats{Rows4: 50, Rows6: 50}, Stats{Rows4: 50, Rows6: 19}, 10, 0.3, true},
		{"Tor 允许缩水更多", Stats{Rows4: 100}, Stats{Rows4: 45}, 10, 0.6, false},
		{"Tor 也不能缩水过头", Stats{Rows4: 100}, Stats{Rows4: 39}, 10, 0.6, true},
		{"增长不限", Stats{Rows4: 100}, Stats{Rows4: 5000}, 10, 0.3, false},
	}
	for _, c := range cases {
		err := CheckListReplace(c.prev, c.next, c.min, c.shrink)
		if (err != nil) != c.bad || (err != nil && !errors.Is(err, ErrBadData)) {
			t.Errorf("%s：err=%v，期望拒绝=%v", c.name, err, c.bad)
		}
	}
}

func TestClassifyListHits(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		kind Kind
		conf Confidence
		ev   string
	}{
		{"Tor 出口", Input{Found: true, ASN: 1, ASName: "SOME-HOSTING", Country: "DE", Tor: true}, KindTor, ConfHigh, "list:tor_exit"},
		{"Tor 压过厂商机房", Input{Found: true, ASName: "AMAZON-02", Country: "US", Tor: true}, KindTor, ConfHigh, "list:tor_exit"},
		{"扫描器压过 Tor", Input{Found: true, ASName: "CENSYS-ARIN-01", Country: "US", Tor: true}, KindScanner, ConfHigh, "asn_name:CENSYS"},
		{"内网压过 Tor", Input{Tor: true, GeoKind: "private"}, KindPrivate, ConfHigh, "geo:private"},
		{"云名单命中、AS 名没有线索", Input{Found: true, ASName: "ACME-CUSTOMER-LTD", Country: "DE", CloudList: "aws"}, KindDatacenter, ConfMedium, "list:aws"},
		{"厂商机房压过云名单", Input{Found: true, ASName: "AMAZON-02", Country: "US", CloudList: "aws"}, KindDatacenter, ConfHigh, "asn_vendor:AMAZON"},
		{"ip2region 机房压过云名单", Input{Found: true, ASName: "ACME", Country: "CN", GeoKind: "datacenter", CloudList: "gcp"}, KindDatacenter, ConfMedium, "geo:datacenter"},
		{"云名单压过教育网名字", Input{Found: true, ASName: "STATE-UNIVERSITY", Country: "US", CloudList: "gcp"}, KindDatacenter, ConfMedium, "list:gcp"},
		{"云名单压过运营商名字", Input{Found: true, ASName: "CHINANET-BACKBONE", Country: "CN", CloudList: "aws"}, KindDatacenter, ConfMedium, "list:aws"},
		{"没命中名单、没线索", Input{Found: true, ASName: "ACME-CUSTOMER-LTD", Country: "DE"}, KindUnknown, "", ""},
	}
	for _, c := range cases {
		got := Classify(c.in)
		if got.Kind != c.kind || got.Confidence != c.conf || (c.ev != "" && (len(got.Evidence) != 1 || got.Evidence[0] != c.ev)) {
			t.Errorf("%s：得 %s/%s %v，应为 %s/%s %s", c.name, got.Kind, got.Confidence, got.Evidence, c.kind, c.conf, c.ev)
		}
	}
	if !Classify(Input{Found: true, Country: "CN", ASName: "ACME", CloudList: "aws"}).Domestic {
		t.Error("国内属性仍按 ASN 国家码判断")
	}
}

// 真实文件冒烟：只在设了 IPLIST_REAL_DIR（里面放 aws.json、gcp.json、tor.txt）时跑，打印各名单规模供记录。
func TestRealListFilesSmoke(t *testing.T) {
	dir := os.Getenv("IPLIST_REAL_DIR")
	if dir == "" {
		t.Skip("未设 IPLIST_REAL_DIR")
	}
	for name, parse := range map[string]func(r *os.File) ([]netip.Prefix, error){
		"aws.json": func(f *os.File) ([]netip.Prefix, error) { return ParseAWSRanges(f, DefaultListLimits) },
		"gcp.json": func(f *os.File) ([]netip.Prefix, error) { return ParseGCPRanges(f, DefaultListLimits) },
		"tor.txt":  func(f *os.File) ([]netip.Prefix, error) { return ParsePrefixList(f, DefaultListLimits) },
	} {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		ps, err := parse(f)
		f.Close()
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		set := NewPrefixSet(ps)
		st := set.Stats()
		t.Logf("%s：原始 %d 条，合并后 v4 %d 段 v6 %d 段，v4 覆盖 %d 个地址", name, len(ps), st.Rows4, st.Rows6, st.Addrs4)
		for _, p := range ps {
			if !set.Contains(p.Addr()) {
				t.Fatalf("%s：%s 的首地址应在集合里", name, p)
			}
		}
	}
}

func TestPrefixSetPrefixesMatchesEncode(t *testing.T) {
	// 先核对单地址的边界再展开：区间终点算错（比如越过 32 位）时，下面的展开会一路生成几十亿条前缀把内存吃光，
	// 要在这里就失败，而不是靠进程被杀。
	one := NewPrefixSet([]netip.Prefix{netip.MustParsePrefix("203.0.113.5/32")})
	if st := one.Stats(); st.Rows4 != 1 || st.Addrs4 != 1 {
		t.Fatalf("单个 /32 应恰好覆盖 1 个地址：%+v", st)
	}
	if one.Contains(netip.MustParseAddr("203.0.113.6")) || one.Contains(netip.MustParseAddr("203.0.113.4")) {
		t.Fatal("单个 /32 不该包含相邻地址")
	}
	set := NewPrefixSet([]netip.Prefix{
		netip.MustParsePrefix("198.51.100.0/25"), netip.MustParsePrefix("198.51.100.128/25"),
		netip.MustParsePrefix("203.0.113.5/32"), netip.MustParsePrefix("2001:db8::/32"),
	})
	var lines []string
	for _, p := range set.Prefixes() {
		lines = append(lines, p.String())
	}
	got := strings.Join(lines, "\n") + "\n"
	if got != string(set.Encode()) {
		t.Fatalf("Prefixes 与 Encode 不一致：\n%s\n%s", got, set.Encode())
	}
	if want := []string{"198.51.100.0/24", "203.0.113.5/32", "2001:db8::/32"}; strings.Join(lines, ",") != strings.Join(want, ",") {
		t.Fatalf("展开不对：%v", lines)
	}
	var nilSet *PrefixSet
	if len(nilSet.Prefixes()) != 0 {
		t.Fatal("nil 集合应当返回空")
	}
}
