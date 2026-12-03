package tlsfp

import (
	"crypto/tls"
	"testing"
)

// 边界值的另一侧：session_id 恰为 32 字节是合法的。
func TestParseAcceptsMaxSessionID(t *testing.T) {
	spec := helloSpec{legacyVer: 0x0303, ciphers: []uint16{0x1301}, sessionID: make([]byte, 32), noExts: true}
	if _, err := ParseRecord(spec.record()); err != nil {
		t.Fatal(err)
	}
}

// 版本字段为 0 是解析不出版本，不是「很老的客户端」。
func TestClassifyVersionZeroIsNotLegacy(t *testing.T) {
	h, err := ParseHandshake(helloSpec{legacyVer: 0, ciphers: []uint16{0x1301}, noExts: true}.build())
	if err != nil {
		t.Fatal(err)
	}
	if v := Classify(h); v.Scanner() {
		t.Fatalf("版本 0 被判为 %+v", v)
	}
}

func TestFromClientHelloInfoFields(t *testing.T) {
	h := FromClientHelloInfo(&tls.ClientHelloInfo{
		CipherSuites:      []uint16{0x0a0a, 0x1301},
		Extensions:        []uint16{0x0a0a, 0x0000, 0x0010, 0x000d, 0x002b},
		SignatureSchemes:  []tls.SignatureScheme{0x0403, 0x0804},
		SupportedProtos:   []string{"h2", "http/1.1"},
		SupportedVersions: []uint16{0x7a7a, 0x0304, 0x0303},
	})
	if !h.HasSNI || string(h.ALPN) != "h2" || h.Version != 0x0304 {
		t.Fatalf("字段不对：%+v", h)
	}
	if len(h.SigAlgs) != 2 || h.SigAlgs[0] != 0x0403 || h.SigAlgs[1] != 0x0804 {
		t.Fatalf("签名算法不对：%v", h.SigAlgs)
	}
	if len(h.Ciphers) != 2 || len(h.Extensions) != 5 {
		t.Fatalf("套件或扩展不对：%+v", h)
	}
	if a, _, _ := h.Parts(); a != "t13d0104h2" {
		t.Fatalf("a = %s", a)
	}

	// 没有 server_name 扩展：没有 SNI，即使 ServerName 里有值也不信（标准库不会这样，但不能依赖）
	h = FromClientHelloInfo(&tls.ClientHelloInfo{ServerName: "x.example", Extensions: []uint16{0x000d}})
	if h.HasSNI {
		t.Fatal("没有 server_name 扩展却认为有 SNI")
	}
	// 第一个 ALPN 为空串当作没有
	if h = FromClientHelloInfo(&tls.ClientHelloInfo{SupportedProtos: []string{"", "h2"}}); h.ALPN != nil {
		t.Fatalf("ALPN = %q", h.ALPN)
	}
	// SupportedVersions 的 GREASE 与顺序不影响有效版本
	if h = FromClientHelloInfo(&tls.ClientHelloInfo{SupportedVersions: []uint16{0x0303, 0xfafa, 0x0302}}); h.Version != 0x0303 {
		t.Fatalf("Version = %#x", h.Version)
	}
}
