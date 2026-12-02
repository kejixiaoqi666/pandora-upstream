package ipintel

import (
	"compress/gzip"
	"net/netip"
	"os"
	"slices"
	"testing"
)

// 名字都取自 2026-10-30 的 iptoasn 真实数据，期望是「该有的类」；表里每一行都是一条判断依据，改规则先改这里。
func TestClassifyTable(t *testing.T) {
	cases := []struct {
		name     string
		in       Input
		kind     Kind
		conf     Confidence
		domestic bool
		evidence string // 其中必须有这条
	}{
		// 机房：云厂商（高把握）
		{"阿里云", Input{Found: true, ASN: 45102, ASName: "ALIBABA-CN-NET Alibaba US Technology Co., Ltd.", Country: "CN"}, KindDatacenter, ConfHigh, true, "asn_vendor:ALIBABA"},
		{"腾讯云", Input{Found: true, ASN: 132203, ASName: "TENCENT-NET-AP-CN Tencent Building, Kejizhongyi Avenue", Country: "CN"}, KindDatacenter, ConfHigh, true, "asn_vendor:TENCENT"},
		{"华为云", Input{Found: true, ASN: 55990, ASName: "HWCSNET Huawei Cloud Service data center", Country: "CN"}, KindDatacenter, ConfHigh, true, "asn_vendor:HWCSNET"},
		{"天翼云", Input{Found: true, ASN: 58519, ASName: "CHINATELECOM-CTCLOUD Cloud Computing Corporation", Country: "CN"}, KindDatacenter, ConfHigh, true, "asn_vendor:CTCLOUD"},
		{"淘宝", Input{Found: true, ASN: 24429, ASName: "TAOBAO Zhejiang Taobao Network Co.,Ltd", Country: "CN"}, KindUnknown, "", true, ""}, // 电商自用网络，不是云，不猜
		{"Google", Input{Found: true, ASN: 15169, ASName: "GOOGLE", Country: "US"}, KindDatacenter, ConfHigh, false, "asn_vendor:GOOGLE"},
		{"AWS", Input{Found: true, ASN: 16509, ASName: "AMAZON-02", Country: "US"}, KindDatacenter, ConfHigh, false, "asn_vendor:AMAZON"},
		{"Cloudflare", Input{Found: true, ASN: 13335, ASName: "CLOUDFLARENET", Country: "US"}, KindDatacenter, ConfHigh, false, "asn_vendor:CLOUDFLARE"},
		{"OVH 整词", Input{Found: true, ASN: 16276, ASName: "OVH", Country: "FR"}, KindDatacenter, ConfHigh, false, "asn_vendor:OVH"},
		{"短厂商词不做前缀匹配", Input{Found: true, ASN: 64500, ASName: "OVHEAD-SERVICES", Country: "US"}, KindUnknown, "", false, ""},
		{"DigitalOcean", Input{Found: true, ASN: 14061, ASName: "DIGITALOCEAN-ASN", Country: "US"}, KindDatacenter, ConfHigh, false, "asn_vendor:DIGITALOCEAN"},
		// 机房：通用词（中等）
		{"运营商 IDC 子网", Input{Found: true, ASN: 23724, ASName: "CHINANET-IDC-BJ-AP IDC, China Telecommunications Corporation", Country: "CN"}, KindDatacenter, ConfMedium, true, "asn_word:IDC"},
		{"移动互联网数据中心", Input{Found: true, ASN: 139080, ASName: "CMNET-SCIDC-CN The Internet Data Center of Sichuan Mobile Communication Company Limited", Country: "CN"}, KindDatacenter, ConfMedium, true, "asn_word:IDC"},
		{"Data Center 两个词", Input{Found: true, ASN: 64500, ASName: "EXAMPLE The Data Center Ltd", Country: "DE"}, KindDatacenter, ConfMedium, false, "asn_word:DATA_CENTER"},
		{"托管词", Input{Found: true, ASN: 64501, ASName: "ACME-HOSTING", Country: "NL"}, KindDatacenter, ConfMedium, false, "asn_word:HOSTING"},
		// 扫描器
		{"Censys", Input{Found: true, ASN: 398324, ASName: "CENSYS-ARIN-01", Country: "US"}, KindScanner, ConfHigh, false, "asn_name:CENSYS"},
		{"Shadowserver", Input{Found: true, ASN: 22168, ASName: "SHADOWSERVER-FOUNDATION", Country: "US"}, KindScanner, ConfHigh, false, "asn_name:SHADOWSERVER"},
		{"AlphaStrike", Input{Found: true, ASN: 42969, ASName: "ALPHASTRIKE", Country: "DE"}, KindScanner, ConfHigh, false, "asn_name:ALPHASTRIKE"},
		{"名字里只是含 CENSYS 字样的别家不算", Input{Found: true, ASN: 133413, ASName: "LICENSYS-AS-AP LicenSys", Country: "AU"}, KindUnknown, "", false, ""},
		// 教育、移动、固网
		{"教育网", Input{Found: true, ASN: 4538, ASName: "ERX-CERNET-BKB China Education and Research Network Center", Country: "CN"}, KindEducation, ConfMedium, true, "asn_name:CERNET"},
		{"移动省网", Input{Found: true, ASN: 56046, ASName: "CMNET-JIANGSU-AP China Mobile communications corporation", Country: "CN"}, KindMobile, ConfMedium, true, "asn_name:CMNET"},
		{"电信骨干不判机房", Input{Found: true, ASN: 4134, ASName: "CHINANET-BACKBONE No.31,Jin-rong Street", Country: "CN"}, KindISP, ConfMedium, true, "asn_name:CHINANET"},
		{"联通骨干", Input{Found: true, ASN: 4837, ASName: "CHINA169-BACKBONE CHINA UNICOM China169 Backbone", Country: "CN"}, KindISP, ConfMedium, true, "asn_name:CHINA169"},
		// ip2region 补充
		{"ASN 没查到，ip2region 说机房", Input{Found: false, GeoKind: "datacenter", GeoCountry: "中国"}, KindDatacenter, ConfMedium, true, "geo:datacenter"},
		{"ASN 与 ip2region 都说机房", Input{Found: true, ASN: 45102, ASName: "ALIBABA-CN-NET", Country: "CN", GeoKind: "datacenter"}, KindDatacenter, ConfHigh, true, "geo:datacenter"},
		{"ASN 看不出，ip2region 说住宅", Input{Found: true, ASN: 64502, ASName: "SOMENET", Country: "CN", GeoKind: "residential"}, KindISP, ConfMedium, true, "geo:residential"},
		{"ASN 没查到，ip2region 说教育网", Input{Found: false, GeoKind: "education", GeoCountry: "中国"}, KindEducation, ConfMedium, true, "geo:education"},
		{"ASN 没查到，ip2region 说移动", Input{Found: false, GeoKind: "mobile", GeoCountry: "中国"}, KindMobile, ConfMedium, true, "geo:mobile"},
		// 私有、未知
		{"回环", Input{GeoKind: "loopback"}, KindPrivate, ConfHigh, false, "geo:loopback"},
		{"内网", Input{GeoKind: "private"}, KindPrivate, ConfHigh, false, "geo:private"},
		{"什么都没有", Input{}, KindUnknown, "", false, ""},
		{"查到 ASN 但名字没线索", Input{Found: true, ASN: 64503, ASName: "FOO-BAR-NET", Country: "BR"}, KindUnknown, "", false, ""},
		{"表里没有 + ip2region 中国 = 国内", Input{Found: false, GeoCountry: "中国"}, KindUnknown, "", true, ""},
		{"香港不算国内", Input{Found: true, ASN: 64504, ASName: "HK-NET", Country: "HK"}, KindUnknown, "", false, ""},
		{"表里没有 + ip2region 香港不算国内", Input{Found: false, GeoCountry: "中国香港"}, KindUnknown, "", false, ""},
		// 港澳台：ASN 表记 CN，ip2region 记「中国|香港特别行政区」，以后者为准
		{"阿里云香港（ASN 表 CN）不算国内", Input{Found: true, ASN: 45102, ASName: "ALIBABA-CN-NET", Country: "CN", GeoCountry: "中国", GeoRegion: "香港特别行政区", GeoKind: "datacenter"}, KindDatacenter, ConfHigh, false, "asn_vendor:ALIBABA"},
		{"腾讯云香港不算国内", Input{Found: true, ASN: 132203, ASName: "TENCENT-NET-AP-CN", Country: "CN", GeoCountry: "中国", GeoRegion: "香港特别行政区"}, KindDatacenter, ConfHigh, false, "asn_vendor:TENCENT"},
		{"表里没有 + 省份是澳门不算国内", Input{Found: false, GeoCountry: "中国", GeoRegion: "澳门特别行政区"}, KindUnknown, "", false, ""},
		{"netcup", Input{Found: true, ASN: 197540, ASName: "NETCUP-AS netcup GmbH", Country: "DE"}, KindDatacenter, ConfHigh, false, "asn_vendor:NETCUP"},
		{"没查到时名字线索无效", Input{Found: false, ASName: "ALIBABA-CN-NET"}, KindUnknown, "", false, ""},
	}
	for _, c := range cases {
		got := Classify(c.in)
		if got.Kind != c.kind || got.Confidence != c.conf || got.Domestic != c.domestic {
			t.Errorf("%s: 得到 kind=%s conf=%s domestic=%v，期望 %s %s %v（%+v）", c.name, got.Kind, got.Confidence, got.Domestic, c.kind, c.conf, c.domestic, got.Evidence)
			continue
		}
		if c.evidence != "" && !slices.Contains(got.Evidence, c.evidence) {
			t.Errorf("%s: 依据里没有 %q：%v", c.name, c.evidence, got.Evidence)
		}
		if c.kind == KindUnknown && len(got.Evidence) != 0 {
			t.Errorf("%s: unknown 不该带依据：%v", c.name, got.Evidence)
		}
	}
}

// 运营商骨干与教育网永远不能被判成机房（国内机房策略会封机房，误封家宽是最坏的结果）。
func TestClassifyCarrierBackbonesNeverDatacenter(t *testing.T) {
	names := []string{
		"CHINANET-BACKBONE No.31,Jin-rong Street", "CHINAMOBILE-CN China Mobile Communications Group Co., Ltd.",
		"CNCGROUP-GZ China Unicom Guangzhou network", "CHINA169-BACKBONE CHINA UNICOM China169 Backbone",
		"CHINA169-BJ China Unicom Beijing Province Network", "CHINANET-SH-AP China Telecom Group",
		"CHINATELECOM-CORE-WAN-CN2 China Telecom Next Generation Carrier Network", "CMNET-GUANGDONG-AP China Mobile communications corporation",
		"ERX-CERNET-BKB China Education and Research Network Center", "CTTNET China TieTong Telecommunications Corporation",
		"CUII CHINA UNICOM Industrial Internet Backbone", "CHINATELECOM-JIANGSU-SUZHOU-5G-NETWORK CHINATELECOM Jiangsu province Suzhou 5G network",
	}
	for _, n := range names {
		if got := Classify(Input{Found: true, ASName: n, Country: "CN"}); got.Kind == KindDatacenter || got.Kind == KindScanner {
			t.Errorf("%q 被判成 %s", n, got.Kind)
		}
	}
}

// 真实数据过一遍：只在设了 IPINTEL_REAL_FILE 时跑。国内大运营商骨干不得进机房类；几个已知地址要落对类；打印各类数量供人工抽查。
func TestClassifyRealDataset(t *testing.T) {
	path := os.Getenv("IPINTEL_REAL_FILE")
	if path == "" {
		t.Skip("未设 IPINTEL_REAL_FILE")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tab, err := ParseIP2ASN(zr, DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	classify := func(ip string) Class {
		i, ok := tab.Lookup(netip.MustParseAddr(ip))
		return Classify(Input{Found: ok, ASN: i.ASN, ASName: i.Name, Country: i.Country})
	}
	for ip, want := range map[string]Kind{
		"8.8.8.8": KindDatacenter, "1.1.1.1": KindDatacenter, "223.5.5.5": KindDatacenter, "119.29.29.29": KindDatacenter,
		"162.142.125.10":       KindScanner, // Censys
		"2606:4700:4700::1111": KindDatacenter,
	} {
		if got := classify(ip); got.Kind != want {
			t.Errorf("%s = %s（AS%d %s），期望 %s", ip, got.Kind, got.ASN, got.ASName, want)
		}
	}
	// 各类的数量，以及国内被判机房的 ASN（中等把握那批要人工看一眼有没有明显误伤）
	seen := map[uint32]bool{}
	counts := map[string]int{}
	var cnMedium []string
	for _, r := range tab.v4 {
		if seen[r.asn] {
			continue
		}
		seen[r.asn] = true
		m := tab.metas[r.meta]
		c := Classify(Input{Found: true, ASN: r.asn, ASName: m.name, Country: m.country})
		key := string(c.Kind) + "/" + string(c.Confidence)
		if c.Domestic {
			key = "CN:" + key
			if c.Kind == KindDatacenter && c.Confidence == ConfMedium {
				cnMedium = append(cnMedium, m.name)
			}
		}
		counts[key]++
	}
	t.Logf("分类数量 %v", counts)
	slices.Sort(cnMedium)
	t.Logf("国内中等把握机房 %d 个：%v", len(cnMedium), cnMedium)

	for _, asn := range []uint32{4134, 4837, 9808, 4808, 4812, 4538, 17621, 17622, 17623, 56040, 56046} {
		var info Info
		for _, ip := range probeIPs(tab, asn) {
			info, _ = tab.Lookup(ip)
			break
		}
		if info.ASN != asn {
			continue
		}
		if k := Classify(Input{Found: true, ASN: asn, ASName: info.Name, Country: info.Country}).Kind; k == KindDatacenter || k == KindScanner {
			t.Errorf("AS%d %q 被判成 %s", asn, info.Name, k)
		}
	}
}

// probeIPs 在 v4 表里找属于该 ASN 的一个地址（测试辅助）。
func probeIPs(tab *Table, asn uint32) []netip.Addr {
	for _, r := range tab.v4 {
		if r.asn == asn {
			return []netip.Addr{netip.AddrFrom4([4]byte{byte(r.start >> 24), byte(r.start >> 16), byte(r.start >> 8), byte(r.start)})}
		}
	}
	return nil
}

// 物理位置压过 ASN 注册国：阿里云美国段 ASN 记 CN，但归属地（表决后）在美国 → 不算国内；归属地在中国照旧国内。
func TestClassifyDomesticFollowsGeoCountry(t *testing.T) {
	base := Input{Found: true, ASN: 45102, ASName: "Alibaba US Technology Co., Ltd.", Country: "CN"}
	us := base
	us.GeoCountry = "美国"
	if Classify(us).Domestic {
		t.Fatal("归属地在美国不应算国内")
	}
	cn := base
	cn.GeoCountry = "中国"
	if !Classify(cn).Domestic {
		t.Fatal("归属地在中国应算国内")
	}
	none := base
	if !Classify(none).Domestic {
		t.Fatal("没有归属地时沿用 ASN 国家码")
	}
}
