package sniff

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestStreamTLS(t *testing.T) {
	hello := tlsClientHello(t, "Www.Example.COM")
	want := Result{Protocol: TLS, Domain: "www.example.com"}

	// 逐字节到达：收全之前一律不下结论，收全那一刻下结论。
	for i := 1; i < len(hello); i++ {
		if r, done := Stream(hello[:i]); done {
			t.Fatalf("前 %d/%d 字节就下了结论：%+v", i, len(hello), r)
		}
	}
	if r, done := Stream(hello); !done || r != want {
		t.Fatalf("完整 ClientHello：%+v done=%v", r, done)
	}

	// 紧跟 0-RTT 早期数据（应用数据记录）：收全的 ClientHello 之后的字节不影响结论。
	early := append(append([]byte(nil), hello...), 0x17, 3, 3, 0, 3, 'a', 'b', 'c')
	if r, done := Stream(early); !done || r != want {
		t.Fatalf("带早期数据：%+v done=%v", r, done)
	}

	// 握手消息拆进三条记录，其中一条只有 1 字节。
	hs := handshakeOf(t, hello)
	split := records(hs, 1, len(hs)/2)
	if r, done := Stream(split); !done || r != want {
		t.Fatalf("跨记录：%+v done=%v", r, done)
	}
	if _, done := Stream(split[:len(split)-1]); done {
		t.Fatal("跨记录、最后一条没收全就下了结论")
	}

	// 没有 SNI（客户端按 IP 连）。
	if r, done := Stream(tlsClientHello(t, "")); !done || r != (Result{Protocol: TLS}) {
		t.Fatalf("无 SNI：%+v done=%v", r, done)
	}

	// 握手没拼完就来了别的记录：认出 tls、不再等。
	mixed := append(records(hs[:10]), 0x17, 3, 3, 0, 1, 0)
	if r, done := Stream(mixed); !done || r != (Result{Protocol: TLS}) {
		t.Fatalf("握手中途换记录：%+v done=%v", r, done)
	}
	// 记录长度为 0 或超过上限、版本高字节不是 3。
	for _, b := range [][]byte{{0x16, 3, 1, 0, 0}, {0x16, 3, 1, 0x41, 0x01}, {0x16, 4, 1, 0, 5}} {
		if r, done := Stream(b); !done || r.Domain != "" {
			t.Errorf("% x：%+v done=%v", b, r, done)
		}
	}
	// 握手类型不是 ClientHello。
	if r, done := Stream(records([]byte{2, 0, 0, 1, 0})); !done || r != (Result{Protocol: TLS}) {
		t.Fatalf("ServerHello：%+v done=%v", r, done)
	}
}

// TestStreamTLSMalformedLengths 把一份真 ClientHello 的每个字节分别改成 0x00 与 0xff，再把它从每个位置
// 截短（同时改小记录与握手长度，让它「收全」但内部长度越界）：都不能 panic，结论要么是认不出域名，
// 要么是规整过的域名。读取器少一处越界检查，这里就会 panic。
func TestStreamTLSMalformedLengths(t *testing.T) {
	hs := handshakeOf(t, tlsClientHello(t, "a.example.com"))
	for i := range hs {
		for _, v := range []byte{0x00, 0xff} {
			m := append([]byte(nil), hs...)
			m[i] = v
			r, _ := Stream(records(m))
			checkResult(t, r)
		}
	}
	for n := 4; n < len(hs); n++ {
		m := append([]byte(nil), hs[:n]...)
		body := n - 4
		m[1], m[2], m[3] = byte(body>>16), byte(body>>8), byte(body)
		r, done := Stream(records(m))
		if !done {
			t.Fatalf("截到 %d 字节、长度已改小，应当下结论", n)
		}
		checkResult(t, r)
	}
}

func TestStreamHTTP(t *testing.T) {
	cases := []struct {
		in   string
		want Result
		done bool
	}{
		{"GET / HTTP/1.1\r\nHost: Example.COM:8080\r\nAccept: */*\r\n\r\n", Result{HTTP, "example.com"}, true},
		{"POST /x HTTP/1.1\r\nUser-Agent: a\r\nhost:api.example.net\r\n", Result{HTTP, "api.example.net"}, true},
		{"CONNECT example.org:443 HTTP/1.1\r\nHost: example.org:443\r\n\r\n", Result{HTTP, "example.org"}, true},
		{"GET / HTTP/1.1\nHost: lf-only.example.com\n\n", Result{HTTP, "lf-only.example.com"}, true},
		{"GET / HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.1\r\nHost: [2001:db8::1]:80\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.1\r\nHost: bad host.example\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.0\r\n\r\n", Result{HTTP, ""}, true},
		{"GET / HTTP/1.1\r\nHost: exa", Result{HTTP, ""}, false},
		{"GET / HTTP/1.1", Result{HTTP, ""}, false},
		{"PO", Result{}, false},
		{"PU", Result{}, false},
		{"GETX / HTTP/1.1\r\n", Result{}, true},
		{"PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n", Result{}, true},
		{"SSH-2.0-OpenSSH_9.6\r\n", Result{}, true},
		{"\x05\x01\x00", Result{}, true},
		// 只解析前 MaxBytes：之后的 Host 不算，攒满即下结论
		{"GET / HTTP/1.1\r\nX-Pad: " + strings.Repeat("a", MaxBytes) + "\r\nHost: late.example.com\r\n\r\n", Result{HTTP, ""}, true},
	}
	for _, c := range cases {
		r, done := Stream([]byte(c.in))
		if r != c.want || done != c.done {
			t.Errorf("%q：得 %+v done=%v，要 %+v done=%v", c.in, r, done, c.want, c.done)
		}
	}
}

func TestStreamBitTorrent(t *testing.T) {
	bt := []byte("\x13BitTorrent protocol\x00\x00\x00\x00\x00\x10\x00\x05")
	if r, done := Stream(bt); !done || r != (Result{Protocol: BitTorrent}) {
		t.Fatalf("bt：%+v done=%v", r, done)
	}
	if _, done := Stream(bt[:10]); done {
		t.Fatal("bt 头没收全不该下结论")
	}
	if r, done := Stream([]byte("\x13BitTorrent protocoX")); !done || r != (Result{}) {
		t.Fatalf("像 bt 又不是：%+v done=%v", r, done)
	}
	if _, done := Stream(nil); done {
		t.Fatal("空数据不该下结论")
	}
}

// TestStreamDoneIsStable：下了结论之后再多给字节，结论不变。转发时客户端的字节分几次到达，
// 早到的那次下的结论必须就是最终结论。
func TestStreamDoneIsStable(t *testing.T) {
	hello := tlsClientHello(t, "stable.example.com")
	inputs := [][]byte{
		hello,
		append(append([]byte(nil), hello...), 0x17, 3, 3, 0, 2, 9, 9),
		[]byte("GET /a HTTP/1.1\r\nHost: s.example.com\r\nHost: other.example.com\r\n\r\nbody"),
		[]byte("\x13BitTorrent protocol\x00\x00"),
		[]byte("SSH-2.0-x\r\n"),
	}
	for _, in := range inputs {
		final, finalDone := Stream(in)
		for k := 1; k <= len(in); k++ {
			r, done := Stream(in[:k])
			if done && (!finalDone || r != final) {
				t.Fatalf("%q 前 %d 字节下了结论 %+v，全部字节的结论是 %+v done=%v", in, k, r, final, finalDone)
			}
		}
	}
}

func TestNormalizeDomain(t *testing.T) {
	for in, want := range map[string]string{
		"A.Example.COM.":                       "a.example.com",
		"xn--fsq.example":                      "xn--fsq.example",
		"x_y.example.com":                      "x_y.example.com",
		"192.0.2.1":                            "",
		"2001:db8::1":                          "",
		"bad host":                             "",
		"例子.example":                           "",
		"":                                     "",
		".":                                    "",
		string(bytes.Repeat([]byte("a"), 254)): "",
	} {
		if got := normalizeDomain([]byte(in)); got != want {
			t.Errorf("%q → %q，要 %q", in, got, want)
		}
	}
}

func TestReaderBounds(t *testing.T) {
	r := reader{b: []byte{1, 2, 3}}
	if v := r.bytes(4); v != nil || !r.bad {
		t.Fatal("越界读应置 bad")
	}
	if r.u8() != 0 || r.u16() != 0 || r.varint() != 0 {
		t.Fatal("bad 之后都读零值")
	}
	r = reader{b: []byte{1, 2, 3}}
	if r.bytesN(1<<32+1) != nil || !r.bad {
		t.Fatal("64 位长度超出应置 bad，不能截成小数")
	}
	for _, c := range []struct {
		b    []byte
		want uint64
	}{ // RFC 9000 附录 A.1 的例子
		{[]byte{0x25}, 37},
		{[]byte{0x7b, 0xbd}, 15293},
		{[]byte{0x9d, 0x7f, 0x3e, 0x7d}, 494878333},
		{[]byte{0xc2, 0x19, 0x7c, 0x5e, 0xff, 0x14, 0xe8, 0x8c}, 151288809941952652},
	} {
		r := reader{b: c.b}
		if got := r.varint(); got != c.want || r.bad || len(r.b) != 0 {
			t.Errorf("% x → %d，要 %d", c.b, got, c.want)
		}
	}
	if r := (reader{b: []byte{0x40}}); r.varint() != 0 || !r.bad {
		t.Error("截断的变长整数应置 bad")
	}
}

// 慢滴（客户端每次只发 1 字节）的总开销随字节数线性增长，不能每来一个字节就把攒下的从头再解一遍（#117 审查阻塞 4）：
// 喂 4 倍的字节，用时要明显少于 16 倍（平方）。取 5 次里最快的一次，压掉调度噪声。
func TestStreamSnifferSlowDripIsLinear(t *testing.T) {
	tlsDrip := func(n int) []byte { // 握手头声明 16KiB 的 ClientHello，之后每条记录只带 1 字节正文
		b := []byte{0x16, 3, 1, 0, 4, 1, 0, 0x40, 0}
		for len(b) < n {
			b = append(b, 0x16, 3, 1, 0, 1, 'x')
		}
		return b
	}
	httpDrip := func(n int) []byte { // 一行很长、一直不换行的请求头
		return []byte("GET / HTTP/1.1\r\nX-Pad: " + strings.Repeat("a", n))
	}
	feed := func(in []byte) time.Duration {
		best := time.Duration(1 << 62)
		for range 5 {
			var s StreamSniffer
			start := time.Now()
			for i := range in {
				s.Add(in[i : i+1])
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	for name, gen := range map[string]func(int) []byte{"tls": tlsDrip, "http": httpDrip} {
		small, big := feed(gen((MaxBytes-64)/4)), feed(gen(MaxBytes-64))
		if ratio := float64(big) / float64(small); ratio > 8 {
			t.Errorf("%s：字节多 4 倍，用时多 %.1f 倍（%v → %v），不是线性的", name, ratio, small, big)
		}
	}
}
