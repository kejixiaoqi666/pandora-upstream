package tlsfp

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

// tapConn 记下对端写进来的头几个字节。
type tapConn struct {
	net.Conn
	buf []byte
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if len(c.buf) < 1<<15 {
		c.buf = append(c.buf, p[:n]...)
	}
	return n, err
}

// bothViews 让 client 对一个真的 tls.Server 握手：一边在 GetConfigForClient 里拿 ClientHelloInfo，
// 一边从线上抓原始字节，返回两种方式得到的 Hello。
func bothViews(t *testing.T, client func(net.Conn)) (fromInfo, fromBytes *Hello) {
	t.Helper()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	_ = c2.SetDeadline(time.Now().Add(5 * time.Second))
	tap := &tapConn{Conn: c2}
	got := make(chan *Hello, 1)
	cfg := &tls.Config{GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		got <- FromClientHelloInfo(info)
		return nil, io.EOF // 到此为止，不需要证书
	}}
	go client(c1)
	_ = tls.Server(tap, cfg).Handshake()
	select {
	case fromInfo = <-got:
	default:
		t.Fatal("没有进 GetConfigForClient")
	}
	fromBytes, err := ParseRecord(tap.buf)
	if err != nil {
		t.Fatal(err)
	}
	return fromInfo, fromBytes
}

func TestFromClientHelloInfoMatchesRawParse(t *testing.T) {
	check := func(name string, client func(net.Conn)) {
		for i := 0; i < 8; i++ {
			a, b := bothViews(t, client)
			if a.JA4() != b.JA4() {
				t.Fatalf("%s：标准库视图 %s 与原始字节 %s 不一致", name, a.JA4(), b.JA4())
			}
			if Classify(a) != Classify(b) {
				t.Fatalf("%s：分类不一致", name)
			}
		}
	}
	for name, id := range realClientPresets {
		for _, sni := range []string{"example.com", ""} {
			check(name+"/"+sni, func(c net.Conn) {
				_ = utls.UClient(c, &utls.Config{ServerName: sni, InsecureSkipVerify: true}, id).Handshake()
			})
		}
	}
	for i, cfg := range []*tls.Config{
		{ServerName: "example.com", InsecureSkipVerify: true},
		{ServerName: "example.com", InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}},
		{InsecureSkipVerify: true},
		{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12},
	} {
		cfg := cfg
		check("go-"+string(rune('a'+i)), func(c net.Conn) { _ = tls.Client(c, cfg).Handshake() })
	}
}

func TestFromClientHelloInfoNil(t *testing.T) {
	if FromClientHelloInfo(nil) != nil {
		t.Fatal("nil 输入应得到 nil")
	}
}
