package tlsfp

import (
	"bufio"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

// loadVectors 读 testdata 里一个文件的全部 ClientHello 记录（每行一条十六进制）。
func loadVectors(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var out [][]byte
	for sc.Scan() {
		b, err := hex.DecodeString(sc.Text())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out = append(out, b)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s 里没有向量", name)
	}
	return out
}

func readRecord(t *testing.T, c net.Conn) []byte {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, recordHeaderLen)
	if _, err := io.ReadFull(c, hdr); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, int(hdr[3])<<8|int(hdr[4]))
	if _, err := io.ReadFull(c, body); err != nil {
		t.Fatal(err)
	}
	return append(hdr, body...)
}

// utlsHello 让 utls 按预设握手一次，截下它发出的第一条记录。
func utlsHello(t *testing.T, id utls.ClientHelloID, sni string) []byte {
	t.Helper()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	u := utls.UClient(c1, &utls.Config{ServerName: sni, InsecureSkipVerify: true}, id)
	go func() { _ = u.Handshake() }()
	return readRecord(t, c2)
}

func stdHello(t *testing.T, cfg *tls.Config) []byte {
	t.Helper()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() { _ = tls.Client(c1, cfg).Handshake() }()
	return readRecord(t, c2)
}

type rawExt struct {
	typ  uint16
	data []byte
}

type helloSpec struct {
	legacyVer uint16
	ciphers   []uint16
	exts      []rawExt
	noExts    bool // 不写扩展块（TLS 1.2 以前的写法）
	emptyComp bool // 压缩方法列表为空（不合规）
	sessionID []byte
	// rawCiphers 非空时原样当作套件列表的内容（用来造奇数长度的列表）。
	rawCiphers []byte
}

func be16(v uint16) []byte { return []byte{byte(v >> 8), byte(v)} }

func vec16(b []byte) []byte { return append(be16(uint16(len(b))), b...) }

func vec8(b []byte) []byte { return append([]byte{byte(len(b))}, b...) }

func u16s(vs ...uint16) []byte {
	var out []byte
	for _, v := range vs {
		out = append(out, be16(v)...)
	}
	return out
}

func sniData(host string) []byte {
	return vec16(append([]byte{0}, vec16([]byte(host))...))
}

func alpnData(names ...string) []byte {
	var l []byte
	for _, n := range names {
		l = append(l, vec8([]byte(n))...)
	}
	return vec16(l)
}

// build 拼出一个不带记录头的握手消息。
func (s helloSpec) build() []byte {
	body := be16(s.legacyVer)
	body = append(body, make([]byte, 32)...)
	body = append(body, vec8(s.sessionID)...)
	if s.rawCiphers != nil {
		body = append(body, vec16(s.rawCiphers)...)
	} else {
		body = append(body, vec16(u16s(s.ciphers...))...)
	}
	if s.emptyComp {
		body = append(body, vec8(nil)...)
	} else {
		body = append(body, vec8([]byte{0})...)
	}
	if !s.noExts {
		var exts []byte
		for _, e := range s.exts {
			exts = append(exts, be16(e.typ)...)
			exts = append(exts, vec16(e.data)...)
		}
		body = append(body, vec16(exts)...)
	}
	return append([]byte{1, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}

func (s helloSpec) record() []byte {
	hs := s.build()
	return append([]byte{0x16, 0x03, 0x01, byte(len(hs) >> 8), byte(len(hs))}, hs...)
}
