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
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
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

// realityH3Fixture 是 REALITY over QUIC 的一套测试参数：回落目标（TLS 握手完即关）、
// 服务端密钥与 short id。
type realityH3Fixture struct {
	dest    string
	key     *ecdh.PrivateKey
	shortID [8]byte
}

func newRealityH3Fixture(t *testing.T) realityH3Fixture {
	t.Helper()
	target, err := tls.Listen("tcp", "127.0.0.1:0", testXHTTPServerTLSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = target.Close() })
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
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := realityH3Fixture{dest: target.Addr().String(), key: key}
	copy(f.shortID[:], "pandora1")
	return f
}

func (f realityH3Fixture) dial(t *testing.T, ctx context.Context, addr string) *realityquic.Conn {
	t.Helper()
	conn, err := realityquic.DialAddr(ctx, addr, &realitytls.Config{
		ServerName: "localhost", PublicKey: f.key.PublicKey().Bytes(), ShortId: f.shortID[:],
		InsecureSkipVerify: true, NextProtos: []string{"h3"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	return conn
}

// 读到请求 trailer 时请求必须结束并丢掉它（rejectH3RequestTrailers）。普通 TLS 的
// xhttp-h3 走 apernet/quic-go 模块，它的 v0.59 线没有修复：8KB 的 trailer 解出来约
// 150KB，客户端不发 FIN 就一直占着。REALITY 一路的 fork 已有解码后上限，8190 个引用
// 会先被 fork 拒掉、测不到包装层，所以那一路用一个 fork 收得下的小 trailer，守的是
// ServeH3Reality 也套了包装。
func TestXHTTPH3RequestTrailerEndsRequest(t *testing.T) {
	c, err := ParseConfig(map[string]any{"path": "/xhttp"})
	if err != nil {
		t.Fatal(err)
	}
	type opener func(ctx context.Context) (io.Writer, error)
	for _, tc := range []struct {
		name    string
		trailer []byte
		serve   func(t *testing.T, server Server, packet net.PacketConn) (closeServer func(), open opener)
	}{
		{
			name: "tls",
			// 帧长 8192 正好等于缺省 server_max_header_bytes，过得了压缩长度检查。
			trailer: h3StaticTrailerBlock(8190),
			serve: func(t *testing.T, server Server, packet net.PacketConn) (func(), opener) {
				h3Server, err := server.ServeH3(packet, testXHTTPServerTLSConfig(t))
				if err != nil {
					t.Fatal(err)
				}
				return func() { _ = h3Server.Close() }, func(ctx context.Context) (io.Writer, error) {
					conn, err := apquic.DialAddr(ctx, packet.LocalAddr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}, nil)
					if err != nil {
						return nil, err
					}
					t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
					return conn.OpenStreamSync(ctx)
				}
			},
		},
		{
			name:    "reality",
			trailer: h3HeaderBlock(t, qpack.HeaderField{Name: "x-pandora-check", Value: "ok"}),
			serve: func(t *testing.T, server Server, packet net.PacketConn) (func(), opener) {
				f := newRealityH3Fixture(t)
				h3Server, err := server.ServeH3Reality(packet, reality.ServerConfig{
					Dest: f.dest, ServerNames: map[string]bool{"localhost": true}, PrivateKey: f.key.Bytes(),
					ShortIDs: map[[8]byte]bool{f.shortID: true}, MaxTimeDiff: time.Minute,
				}, (&net.Dialer{}).DialContext)
				if err != nil {
					t.Fatal(err)
				}
				return func() { _ = h3Server.Close() }, func(ctx context.Context) (io.Writer, error) {
					return f.dial(t, ctx, packet.LocalAddr().String()).OpenStreamSync(ctx)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			closeServer, open := tc.serve(t, server, packet)
			defer closeServer()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			str, err := open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// 不发 FIN：没有包装层时处理器会一直卡在读请求体上。
			if _, err := str.Write(h3PostWithTrailer(t, "/xhttp/", tc.trailer)); err != nil {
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
		})
	}
}

// realityquic fork 移植了上游 v0.59.1 的 trailer 校验：解出来的大小按 MaxHeaderBytes
// 计（RFC 9114 4.2.2，每字段名 + 值 + 32），超出的读请求体报错、不留 trailer；
// trailer 里不许出现的字段（content-length 等）同样拒掉；正常的小 trailer 照收。
// 这里不经 rejectH3RequestTrailers，只测 fork。
func TestRealityQUICH3TrailerDecodedSizeLimit(t *testing.T) {
	f := newRealityH3Fixture(t)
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
			DialContext: (&net.Dialer{}).DialContext, Type: "tcp", Dest: f.dest,
			ServerNames: map[string]bool{"localhost": true}, PrivateKey: f.key.Bytes(),
			ShortIds: map[[8]byte]bool{f.shortID: true}, MaxTimeDiff: time.Minute,
		}),
		MaxHeaderBytes: 8192,
	}
	go func() { _ = server.Serve(packet) }()
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := f.dial(t, ctx, packet.LocalAddr().String())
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
	forbidden := h3HeaderBlock(t, qpack.HeaderField{Name: "content-length", Value: "1"})
	if got := send(forbidden); got.err == nil || len(got.trailer) != 0 {
		t.Fatalf("trailer 里的 content-length 被收下：err=%v trailer=%v", got.err, got.trailer)
	}
	small := h3HeaderBlock(t, qpack.HeaderField{Name: "x-pandora-check", Value: "ok"})
	if got := send(small); got.err != nil || got.trailer.Get("X-Pandora-Check") != "ok" {
		t.Fatalf("正常 trailer：err=%v trailer=%v", got.err, got.trailer)
	}
}
