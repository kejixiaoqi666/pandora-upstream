package sniff

import (
	"crypto/tls"
	"net"
	"testing"
)

// clientHello 用标准库 TLS 客户端生成一份真实的 ClientHello（记录层原样）。
func clientHello(t *testing.T, serverName string) []byte {
	t.Helper()
	c, s := net.Pipe()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, _ := s.Read(buf)
		_ = s.Close()
		got <- buf[:n]
	}()
	_ = tls.Client(c, &tls.Config{ServerName: serverName, InsecureSkipVerify: true}).Handshake()
	_ = c.Close()
	return <-got
}

func TestSniffTLS(t *testing.T) {
	hello := clientHello(t, "Www.Example.com")
	for i := 1; i < len(hello); i++ {
		if _, done := Sniff(hello[:i]); done {
			t.Fatalf("前 %d/%d 字节就下了结论", i, len(hello))
		}
	}
	if r, done := Sniff(hello); !done || r != (Result{Protocol: TLS, Domain: "www.example.com"}) {
		t.Fatalf("完整 ClientHello：%+v done=%v", r, done)
	}

	// 握手拆进两条记录
	body := hello[5:]
	k := len(body) / 3
	var split []byte
	for _, part := range [][]byte{body[:k], body[k:]} {
		split = append(split, 0x16, 3, 1, byte(len(part)>>8), byte(len(part)))
		split = append(split, part...)
	}
	if r, done := Sniff(split); !done || r.Domain != "www.example.com" {
		t.Fatalf("跨记录：%+v done=%v", r, done)
	}

	// 没有 SNI（按 IP 连）
	if r, done := Sniff(clientHello(t, "")); !done || r != (Result{Protocol: TLS}) {
		t.Fatalf("无 SNI：%+v done=%v", r, done)
	}
	// 记录头像 TLS、内容残缺：认出 tls、拿不到域名
	bad := append([]byte{0x16, 3, 1, 0, 8, 1, 0, 0, 4}, 0, 0, 0, 0)
	if r, done := Sniff(bad); !done || r != (Result{Protocol: TLS}) {
		t.Fatalf("残缺握手：%+v done=%v", r, done)
	}
}

func TestSniffHTTP(t *testing.T) {
	cases := []struct {
		in   string
		want Result
		done bool
	}{
		{"GET / HTTP/1.1\r\nHost: Example.COM:8080\r\nAccept: */*\r\n\r\n", Result{HTTP, "example.com"}, true},
		{"POST /x HTTP/1.1\r\nUser-Agent: a\r\nhost:api.test\r\n\r\n", Result{HTTP, "api.test"}, true},
		{"GET / HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.1\r\nHost: [2001:db8::1]:80\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.0\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.1\r\nHost: exa", Result{HTTP, ""}, false},
		{"PO", Result{}, false},
		{"PRI * HTTP/2.0\r\n", Result{}, true},
		{"SSH-2.0-OpenSSH\r\n", Result{}, true},
	}
	for _, c := range cases {
		r, done := Sniff([]byte(c.in))
		if r != c.want || done != c.done {
			t.Errorf("%q：得 %+v done=%v，要 %+v done=%v", c.in, r, done, c.want, c.done)
		}
	}
}

func TestSniffBitTorrentAndOthers(t *testing.T) {
	bt := []byte("\x13BitTorrent protocol\x00\x00\x00\x00")
	if r, done := Sniff(bt); !done || r.Protocol != BitTorrent {
		t.Fatalf("bt：%+v done=%v", r, done)
	}
	if _, done := Sniff(bt[:10]); done {
		t.Fatal("bt 头没收全不该下结论")
	}
	for _, b := range [][]byte{{0x13, 'x'}, {0x05, 0x01, 0x00}, {0x16, 0x01, 0x00}} {
		if r, done := Sniff(b); !done || r != (Result{}) {
			t.Errorf("%x：%+v done=%v", b, r, done)
		}
	}
	if _, done := Sniff(nil); done {
		t.Fatal("空数据不该下结论")
	}
}

func TestNormalizeDomain(t *testing.T) {
	for in, want := range map[string]string{
		"A.Example.COM.": "a.example.com",
		"1.2.3.4":        "",
		"bad host":       "",
		"x_y.test":       "x_y.test",
	} {
		if got := normalizeDomain(in); got != want {
			t.Errorf("%q → %q，要 %q", in, got, want)
		}
	}
}
