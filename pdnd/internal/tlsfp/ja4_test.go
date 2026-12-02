package tlsfp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand"
	"testing"

	utls "github.com/refraction-networking/utls"
)

func sha12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

func fullSpec() helloSpec {
	return helloSpec{
		legacyVer: 0x0303,
		ciphers:   []uint16{0x0a0a, 0x1302, 0x1301},
		exts: []rawExt{
			{0x1a1a, nil},
			{extServerName, sniData("example.com")},
			{extALPN, alpnData("h2", "http/1.1")},
			{extSignatureAlgorithms, vec16(u16s(0x0403, 0x0804))},
			{extSupportedVersions, vec8(u16s(0x2a2a, 0x0304, 0x0303))},
		},
	}
}

// 套件与扩展先去 GREASE 再排序再哈希；签名算法保持原顺序；SNI 与 ALPN 只计数、不进扩展哈希。
func TestJA4Structure(t *testing.T) {
	h, err := ParseRecord(fullSpec().record())
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := h.Parts()
	if want := "t13d0204h2"; a != want {
		t.Errorf("a = %q，期望 %q", a, want)
	}
	if want := sha12("1301,1302"); b != want {
		t.Errorf("b = %q，期望 %q", b, want)
	}
	if want := sha12("000d,002b_0403,0804"); c != want {
		t.Errorf("c = %q，期望 %q", c, want)
	}
	if got, want := h.JA4(), a+"_"+b+"_"+c; got != want {
		t.Errorf("JA4 = %q，期望 %q", got, want)
	}
	if !h.HasSNI || string(h.ALPN) != "h2" || h.Version != 0x0304 || h.LegacyVersion != 0x0303 {
		t.Errorf("字段不对：%+v", h)
	}
}

// 签名算法顺序是指纹的一部分，扩展顺序不是（Chrome 每次握手都打乱扩展）。
func TestJA4OrderSensitivity(t *testing.T) {
	base := fullSpec()
	ja := func(s helloSpec) string {
		h, err := ParseRecord(s.record())
		if err != nil {
			t.Fatal(err)
		}
		return h.JA4()
	}
	want := ja(base)

	shuffled := base
	shuffled.exts = []rawExt{base.exts[4], base.exts[2], base.exts[0], base.exts[3], base.exts[1]}
	if got := ja(shuffled); got != want {
		t.Errorf("扩展顺序不应影响指纹：%s != %s", got, want)
	}

	swapped := base
	swapped.exts = append([]rawExt(nil), base.exts...)
	swapped.exts[3] = rawExt{extSignatureAlgorithms, vec16(u16s(0x0804, 0x0403))}
	if got := ja(swapped); got == want {
		t.Error("签名算法顺序变了，指纹应当变")
	}

	ciphers := base
	ciphers.ciphers = []uint16{0x1301, 0x1302}
	if got := ja(ciphers); got != want {
		t.Errorf("套件顺序与 GREASE 不应影响指纹：%s != %s", got, want)
	}
}

func TestJA4Edges(t *testing.T) {
	parse := func(s helloSpec) *Hello {
		t.Helper()
		h, err := ParseHandshake(s.build())
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	t.Run("没有扩展块", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0301, ciphers: []uint16{0x002f}, noExts: true})
		a, b, c := h.Parts()
		if a != "t10i010000" || b != sha12("002f") || c != "000000000000" {
			t.Errorf("得到 %s_%s_%s", a, b, c)
		}
	})
	t.Run("只有 SNI 与 ALPN：扩展哈希为全零", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{
			{extServerName, sniData("a.example")}, {extALPN, alpnData("http/1.1")}}})
		a, _, c := h.Parts()
		if a != "t12d0102h1" || c != "000000000000" {
			t.Errorf("a=%s c=%s", a, c)
		}
	})
	t.Run("没有签名算法时不带下划线", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{{extSupportedVersions, vec8(u16s(0x0304))}}})
		if _, _, c := h.Parts(); c != sha12("002b") {
			t.Errorf("c = %s", c)
		}
	})
	t.Run("只有 GREASE 套件", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x0a0a}, exts: []rawExt{{0x0a0a, nil}}})
		a, b, c := h.Parts()
		if a != "t12i000000" || b != "000000000000" || c != "000000000000" {
			t.Errorf("得到 %s_%s_%s", a, b, c)
		}
	})
	t.Run("计数封顶 99", func(t *testing.T) {
		for n, want := range map[int]string{98: "t12i980000", 99: "t12i990000", 100: "t12i990000", 120: "t12i990000"} {
			ciphers := make([]uint16, n)
			for i := range ciphers {
				ciphers[i] = uint16(0x0100 + i)
			}
			h := parse(helloSpec{legacyVer: 0x0303, ciphers: ciphers, noExts: true})
			if a, _, _ := h.Parts(); a != want {
				t.Errorf("%d 个套件：a = %s，期望 %s", n, a, want)
			}
		}
	})
	t.Run("supported_versions 取最高的非 GREASE 版本", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{
			{extSupportedVersions, vec8(u16s(0xfafa, 0x0303, 0x0304, 0x0302))}}})
		if h.Version != 0x0304 {
			t.Errorf("Version = %#x", h.Version)
		}
	})
	t.Run("supported_versions 格式坏时退回头里的版本", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{
			{extSupportedVersions, []byte{3, 3, 4, 3}}}})
		if h.Version != 0x0303 {
			t.Errorf("Version = %#x", h.Version)
		}
	})
	t.Run("ALPN 首尾不是字母数字时用十六进制首尾", func(t *testing.T) {
		if got := alpnCode([]byte{0xab, 0x01, 0xcd}); got != "ad" {
			t.Errorf("得到 %q", got)
		}
		if got := alpnCode([]byte("h2")); got != "h2" {
			t.Errorf("得到 %q", got)
		}
		if got := alpnCode([]byte("-x")); got != "28" { // 2d78 的首尾字符
			t.Errorf("得到 %q", got)
		}
		if got := alpnCode(nil); got != "00" {
			t.Errorf("得到 %q", got)
		}
	})
	t.Run("ALPN 扩展体坏了当作没有", func(t *testing.T) {
		for name, data := range map[string][]byte{
			"长度对不上": {0, 9, 2, 'h', '2'},
			"首项为空":  vec16(vec8(nil)),
			"尾部多余":  append(alpnData("h2"), 0),
		} {
			h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{{extALPN, data}}})
			if h.ALPN != nil {
				t.Errorf("%s：ALPN = %q", name, h.ALPN)
			}
		}
	})
	t.Run("重复扩展只取第一个", func(t *testing.T) {
		h := parse(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, exts: []rawExt{
			{extALPN, alpnData("h2")}, {extALPN, alpnData("http/1.1")},
			{extSignatureAlgorithms, vec16(u16s(0x0403))}, {extSignatureAlgorithms, vec16(u16s(0x0804))}}})
		if string(h.ALPN) != "h2" || len(h.SigAlgs) != 1 || h.SigAlgs[0] != 0x0403 {
			t.Errorf("%+v", h)
		}
	})
}

func TestVersionString(t *testing.T) {
	for v, want := range map[uint16]string{
		0x0304: "13", 0x0303: "12", 0x0302: "11", 0x0301: "10", 0x0300: "s3", 0x0002: "s2",
		0xfeff: "d1", 0xfefd: "d2", 0xfefc: "d3", 0x1234: "00", 0: "00",
	} {
		if got := versionString(v); got != want {
			t.Errorf("%#x → %q，期望 %q", v, got, want)
		}
	}
}

func TestIsGREASE(t *testing.T) {
	for v := 0; v < 1<<16; v++ {
		want := false
		for _, g := range []uint16{0x0a0a, 0x1a1a, 0x2a2a, 0x3a3a, 0x4a4a, 0x5a5a, 0x6a6a, 0x7a7a, 0x8a8a, 0x9a9a, 0xaaaa, 0xbaba, 0xcaca, 0xdada, 0xeaea, 0xfafa} {
			if uint16(v) == g {
				want = true
			}
		}
		if IsGREASE(uint16(v)) != want {
			t.Fatalf("IsGREASE(%#04x) = %v", v, !want)
		}
	}
}

// 解析错误的分类：调用方据此区分「还没收完」「不是 TLS」「不是 ClientHello」。
func TestParseErrors(t *testing.T) {
	rec := fullSpec().record()
	hs := fullSpec().build()
	mk := func(b []byte) []byte { // 套上记录头
		return append([]byte{0x16, 0x03, 0x01, byte(len(b) >> 8), byte(len(b))}, b...)
	}
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"空", nil, ErrShort},
		{"不足记录头", rec[:4], ErrShort},
		{"记录体不全", rec[:len(rec)-1], ErrShort},
		{"不是握手记录", append([]byte{0x17}, rec[1:]...), ErrNotHandshake},
		{"版本主号不是 3", append([]byte{0x16, 0x02}, rec[2:]...), ErrNotHandshake},
		{"记录长度为 0", []byte{0x16, 3, 1, 0, 0}, ErrMalformed},
		{"记录长度超 2^14", []byte{0x16, 3, 1, 0x40, 1}, ErrMalformed},
		{"不是 ClientHello", mk(append([]byte{2}, hs[1:]...)), ErrNotHello},
		{"握手头不全", mk([]byte{1, 0}), ErrShort},
		{"ClientHello 跨记录", mk(hs[:len(hs)-10]), ErrFragmented},
		{"记录长度恰为 2^14 但数据没到", []byte{0x16, 3, 1, 0x40, 0}, ErrShort},
		{"session_id 超 32", mk(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, sessionID: make([]byte, 33), noExts: true}.build()), ErrMalformed},
		{"压缩方法为空", mk(helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, noExts: true, emptyComp: true}.build()), ErrMalformed},
		{"套件列表为空", mk(helloSpec{legacyVer: 0x0303, noExts: true}.build()), ErrMalformed},
		{"套件列表奇数字节", mk(helloSpec{legacyVer: 0x0303, rawCiphers: []byte{0x13, 0x01, 0x13}, noExts: true}.build()), ErrMalformed},
		{"扩展块后有多余字节", mk(func() []byte {
			b := append(fullSpec().build(), 0)
			n := len(b) - 4
			b[1], b[2], b[3] = byte(n>>16), byte(n>>8), byte(n)
			return b
		}()), ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRecord(tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v，期望 %v", err, tc.want)
			}
		})
	}
	if _, err := ParseHandshake(hs[:len(hs)-1]); !errors.Is(err, ErrShort) {
		t.Errorf("裸握手消息不全应是 ErrShort，得到 %v", err)
	}
	if _, err := ParseHandshake(hs); err != nil {
		t.Errorf("裸握手消息：%v", err)
	}
}

// 记录体里 ClientHello 之后的字节（同一记录里还塞了别的握手消息）不影响解析。
func TestParseTrailingHandshakeBytes(t *testing.T) {
	hs := append(fullSpec().build(), 0xde, 0xad)
	rec := append([]byte{0x16, 0x03, 0x01, byte(len(hs) >> 8), byte(len(hs))}, hs...)
	if _, err := ParseRecord(rec); err != nil {
		t.Fatal(err)
	}
}

// 任意截断、任意位翻转都不能 panic；截断的输入必须报错。
func TestParseNeverPanics(t *testing.T) {
	var corpus [][]byte
	for _, f := range []string{"curl.hex", "nmap-enum.hex", "nmap-ssl-cert.hex", "openssl-tls12.hex", "openssl-tls13.hex"} {
		corpus = append(corpus, loadVectors(t, f)...)
	}
	corpus = append(corpus, fullSpec().record(), utlsHello(t, utls.HelloChrome_Auto, "example.com"))
	rng := rand.New(rand.NewSource(1))
	for _, v := range corpus {
		for n := 0; n < len(v); n++ {
			if _, err := ParseRecord(v[:n]); err == nil {
				t.Fatalf("截断到 %d/%d 字节应当报错", n, len(v))
			}
		}
		for i := 0; i < 300; i++ {
			m := append([]byte(nil), v...)
			for k := 0; k < 1+rng.Intn(4); k++ {
				m[rng.Intn(len(m))] ^= byte(1 << rng.Intn(8))
			}
			if h, err := ParseRecord(m); err == nil {
				_ = h.JA4()
				_ = Classify(h)
			}
		}
	}
}

func FuzzParseRecord(f *testing.F) {
	f.Add(fullSpec().record())
	f.Add([]byte{0x16, 3, 1, 0, 4, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := ParseRecord(b)
		if err != nil {
			return
		}
		_ = h.JA4()
		_ = Classify(h)
	})
}

// 已发布的 Chrome JA4 套件哈希是 8daaf6152771；Chrome 120 的完整指纹之一是 t13d1516h2_8daaf6152771_02713d6af862。
// 用 utls 的 Chrome 预设握手多次，核对我们的算法与公开值一致。
func TestJA4MatchesPublishedChrome(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 40; i++ {
		h, err := ParseRecord(utlsHello(t, utls.HelloChrome_120, "example.com"))
		if err != nil {
			t.Fatal(err)
		}
		_, b, _ := h.Parts()
		if b != "8daaf6152771" {
			t.Fatalf("套件哈希 %s，期望 Chrome 公布的 8daaf6152771", b)
		}
		seen[h.JA4()] = true
	}
	if !seen["t13d1516h2_8daaf6152771_02713d6af862"] {
		t.Errorf("40 次握手里没有出现公开的 Chrome 120 指纹，得到 %v", seen)
	}
}
