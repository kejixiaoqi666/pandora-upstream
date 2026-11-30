package xhttp

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	realitytls "github.com/aegispanel/nodeagent/internal/reality"
	realityquic "github.com/aegispanel/nodeagent/internal/realityquic"
	realityhttp3 "github.com/aegispanel/nodeagent/internal/realityquic/http3"
	apquic "github.com/apernet/quic-go"
	"github.com/quic-go/qpack"
)

// HTTP/3 请求 trailer 的内存放大（GHSA-vvgj-x9jq-8cj9）：QPACK 静态表 62 号
// （strict-transport-security: max-age=31536000; includesubdomains; preload）编码
// 1 字节，按 RFC 9114 口径解出 101 字节。客户端手写帧，才能在请求头之后直接发
// trailer、并按需不发 FIN。

func h3Frame(typ byte, payload []byte) []byte {
	out := []byte{typ}
	switch n := len(payload); {
	case n < 1<<6:
		out = append(out, byte(n))
	case n < 1<<14:
		out = append(out, byte(n>>8)|0x40, byte(n))
	default:
		out = append(out, byte(n>>24)|0x80, byte(n>>16), byte(n>>8), byte(n))
	}
	return append(out, payload...)
}

func h3HeaderBlock(t *testing.T, fields ...qpack.HeaderField) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := qpack.NewEncoder(&buf)
	for _, f := range fields {
		if err := enc.WriteField(f); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// h3StaticTrailerBlock 是 n 个 1 字节的静态表引用。
func h3StaticTrailerBlock(n int) []byte {
	return append([]byte{0, 0}, bytes.Repeat([]byte{0xc0 | 62}, n)...)
}

func h3PostWithTrailer(t *testing.T, path string, trailer []byte) []byte {
	t.Helper()
	req := h3Frame(0x01, h3HeaderBlock(t,
		qpack.HeaderField{Name: ":method", Value: "POST"}, qpack.HeaderField{Name: ":scheme", Value: "https"},
		qpack.HeaderField{Name: ":authority", Value: "localhost"}, qpack.HeaderField{Name: ":path", Value: path}))
	return append(req, h3Frame(0x01, trailer)...)
}

type h3BodyResult struct {
	err     error
	trailer http.Header
}

// 普通 TLS 的 xhttp-h3 走 apernet/quic-go 模块，它的 v0.59 线没有修复：8KB 的
// trailer 解出来约 150KB，客户端不发 FIN 就一直占着。读到 trailer 时请求必须
// 结束并丢掉它。
func TestXHTTPH3RequestTrailerEndsRequest(t *testing.T) {
	c, err := ParseConfig(map[string]any{"path": "/xhttp"})
	if err != nil {
		t.Fatal(err)
	}
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	results := make(chan h3BodyResult, 1)
	server := Server{Config: c, Handler: func(_ context.Context, session Session) error {
		_, err := io.ReadAll(session.Body)
		results <- h3BodyResult{err: err, trailer: session.Request.Trailer}
		return err
	}}
	h3Server, err := server.ServeH3(packet, testXHTTPServerTLSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer h3Server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := apquic.DialAddr(ctx, packet.LocalAddr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseWithError(0, "") }()
	str, err := conn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 帧长 8192 正好等于缺省 server_max_header_bytes，过得了压缩长度检查；不发 FIN。
	if _, err := str.Write(h3PostWithTrailer(t, "/xhttp/", h3StaticTrailerBlock(8190))); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-results:
		if !errors.Is(got.err, errH3RequestTrailer) || got.trailer != nil {
			t.Fatalf("读到 trailer 后：err=%v，留着 %d 个 trailer 键", got.err, len(got.trailer))
		}
	case <-ctx.Done():
		t.Fatal("带 trailer、不发 FIN 的请求一直挂着")
	}
}

// realityquic fork 移植了上游 v0.59.1 的解码后上限：trailer 解出来的大小按
// MaxHeaderBytes 计（RFC 9114 4.2.2，每字段名 + 值 + 32），超出的读请求体报错、
// 不留 trailer；正常的小 trailer 照收。这里不经 rejectH3RequestTrailers，只测 fork。
func TestRealityQUICH3TrailerDecodedSizeLimit(t *testing.T) {
	target, err := tls.Listen("tcp", "127.0.0.1:0", testXHTTPServerTLSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.(*tls.Conn).Handshake()
			}()
		}
	}()
	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var shortID [8]byte
	copy(shortID[:], "pandora1")
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	results := make(chan h3BodyResult, 2)
	server := &realityhttp3.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			results <- h3BodyResult{err: err, trailer: r.Trailer}
		}),
		TLSConfig: realityhttp3.ConfigureTLSConfig(&realitytls.Config{
			DialContext: (&net.Dialer{}).DialContext, Type: "tcp", Dest: target.Addr().String(),
			ServerNames: map[string]bool{"localhost": true}, PrivateKey: serverKey.Bytes(),
			ShortIds: map[[8]byte]bool{shortID: true}, MaxTimeDiff: time.Minute,
		}),
		MaxHeaderBytes: 8192,
	}
	go func() { _ = server.Serve(packet) }()
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := realityquic.DialAddr(ctx, packet.LocalAddr().String(), &realitytls.Config{
		ServerName: "localhost", PublicKey: serverKey.PublicKey().Bytes(), ShortId: shortID[:],
		InsecureSkipVerify: true, NextProtos: []string{"h3"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseWithError(0, "") }()
	send := func(trailer []byte) h3BodyResult {
		t.Helper()
		str, err := conn.OpenStreamSync(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := str.Write(h3PostWithTrailer(t, "/", trailer)); err != nil {
			t.Fatal(err)
		}
		_ = str.Close()
		select {
		case got := <-results:
			return got
		case <-ctx.Done():
			t.Fatal("服务端没处理完请求")
			return h3BodyResult{}
		}
	}

	// 200 个静态表引用：压缩后 202 字节，远在 MaxHeaderBytes 之内；解出 20200 字节，超出。
	if got := send(h3StaticTrailerBlock(200)); got.err == nil || len(got.trailer) != 0 {
		values := 0
		for _, v := range got.trailer {
			values += len(v)
		}
		t.Fatalf("超限 trailer 被收下：err=%v，%d 个值", got.err, values)
	}
	small := h3HeaderBlock(t, qpack.HeaderField{Name: "x-pandora-check", Value: "ok"})
	if got := send(small); got.err != nil || got.trailer.Get("X-Pandora-Check") != "ok" {
		t.Fatalf("正常 trailer：err=%v trailer=%v", got.err, got.trailer)
	}
}
