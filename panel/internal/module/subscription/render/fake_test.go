package render

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

var fakeAllFormats = []Format{
	FormatClash, FormatClashPremium, FormatStash, FormatSingbox, FormatLoon,
	FormatSurfboard, FormatSurge, FormatQuantumultX, FormatSIP008, FormatShadowrocket, FormatShadowrocketConfig, FormatURI,
}

// collectSecrets 收集节点里所有「该被换掉的」真值：秘密键下的字符串（≥8 字符免得和普通词撞上）与真服务器地址。
func collectSecrets(nodes []Node) []string {
	var out []string
	var walk func(lk string, v any)
	walk = func(lk string, v any) {
		switch x := v.(type) {
		case string:
			if fakeSecretKeys[lk] && len(x) >= 8 {
				out = append(out, x)
			}
		case []any:
			for _, e := range x {
				walk(lk, e)
			}
		case []string:
			for _, e := range x {
				walk(lk, e)
			}
		case map[string]any:
			for k, e := range x {
				walk(strings.ToLower(k), e)
			}
		}
	}
	for _, n := range nodes {
		if n.Host != "" {
			out = append(out, n.Host)
		}
		walk("", n.Config)
	}
	return out
}

// 同种子同输出；不同种子不同输出；名字、协议、端口、倍率一个不变；输入不被改。
func TestFakeNodesShapeAndDeterminism(t *testing.T) {
	nodes := loadNodes(t)
	snapshot := deepCopyNodes(t, nodes)

	a := FakeNodes("user-a", nodes)
	b := FakeNodes("user-a", nodes)
	c := FakeNodes("user-b", nodes)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("同一个种子两次生成的假线路不一致")
	}
	if reflect.DeepEqual(a, c) {
		t.Fatal("不同种子生成了一样的假线路")
	}
	if !reflect.DeepEqual(nodes, snapshot) {
		t.Fatal("FakeNodes 改了传入的线路")
	}
	if len(a) != len(nodes) {
		t.Fatalf("线路数不一致：%d vs %d", len(a), len(nodes))
	}
	for i, n := range nodes {
		f := a[i]
		if f.Name != n.Name || f.Type != n.Type || f.Port != n.Port || f.TrafficRate != n.TrafficRate {
			t.Errorf("线路 %q 的名称/协议/端口/倍率变了：%+v", n.Name, f)
		}
		if n.Host != "" && f.Host == n.Host {
			t.Errorf("线路 %q 的地址没换：%s", n.Name, f.Host)
		}
		if _, err := netip.ParseAddr(n.Host); err == nil {
			// IP 保留前两段
			ra, fa := netip.MustParseAddr(n.Host).Unmap(), netip.MustParseAddr(f.Host)
			if ra.Is4() && !fa.Is4() {
				t.Errorf("线路 %q：IPv4 变成了 %s", n.Name, f.Host)
			}
			if ra.Is4() && !strings.HasPrefix(f.Host, strings.Join(strings.Split(n.Host, ".")[:2], ".")+".") {
				t.Errorf("线路 %q：假 IP %s 没保留前两段（真 %s）", n.Name, f.Host, n.Host)
			}
		}
	}
}

// 真地址与真密钥在任何格式的输出里都不出现；格式照旧能渲染出线路（假线路与真线路一样「写得出来」）。
func TestFakeRealityPublicKeyUsesRawURLBase64(t *testing.T) {
	orig := strings.Repeat("A", 43)
	got := fakeLike("insider/synthetic-diagnostic", "public_key", orig)
	if len(got) != 43 {
		t.Fatalf("REALITY 假公钥长度 = %d，想要 43", len(got))
	}
	if strings.ContainsAny(got, "+/=") {
		t.Fatalf("REALITY 假公钥不是无填充 Base64URL：%q", got)
	}
}

func TestFakeCertificateFingerprintStaysHex(t *testing.T) {
	orig := strings.Repeat("ab", 32)
	got := fakeLike("insider/synthetic-diagnostic", "cert_fingerprint", orig)
	if len(got) != len(orig) {
		t.Fatalf("假证书指纹长度 = %d，想要 %d", len(got), len(orig))
	}
	if !isHex(got) {
		t.Fatalf("假证书指纹不是十六进制：%q", got)
	}
}

func TestFakeRealityShortIDStaysHex(t *testing.T) {
	orig := "0a1b2c3d4e5f6071"
	got := fakeLike("insider/synthetic-diagnostic", "short_id", orig)
	if len(got) != len(orig) {
		t.Fatalf("REALITY 假 short ID 长度 = %d，想要 %d", len(got), len(orig))
	}
	if !isHex(got) {
		t.Fatalf("REALITY 假 short ID 不是十六进制：%q", got)
	}
}

func TestFakeNodesLeakNothingInAnyFormat(t *testing.T) {
	nodes := loadNodes(t)
	secrets := collectSecrets(nodes)
	if len(secrets) == 0 {
		t.Fatal("夹具里没收集到任何秘密值，测试等于没测")
	}
	fakeUUID := FakeProxyUUID("user-a")
	if fakeUUID == fixtureUUID {
		t.Fatal("假代理 UUID 等于真的")
	}
	fakes := FakeNodes("user-a", nodes)
	realRendered, fakeRendered := 0, 0
	for _, f := range fakeAllFormats {
		realOut, _, realCount := renderPlain(f, nodes, fixtureUUID, "", Options{})
		out, _, count := renderPlain(f, fakes, fakeUUID, "", Options{})
		realRendered += realCount
		fakeRendered += count
		if realCount != count {
			t.Errorf("格式 %v：真线路写出 %d 条，假线路写出 %d 条", f, realCount, count)
		}
		text := string(out)
		if strings.Contains(text, fixtureUUID) {
			t.Errorf("格式 %v：输出里出现了真代理 UUID", f)
		}
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("格式 %v：输出里出现了真值 %q", f, s)
			}
		}
		_ = realOut
	}
	if fakeRendered == 0 {
		t.Fatal("没有任何格式写出假线路")
	}
}
