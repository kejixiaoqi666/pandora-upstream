package reality

// Pandora 加的守卫：客户端只带 X25519MLKEM768 混合 key share（没有单独的 X25519）时，
// ServerHandoff 要从混合 key share 里取 X25519 那 32 字节完成 REALITY 认证，
// 并按目标站选的混合组合成服务端握手，客户端协商结果是 X25519MLKEM768。
// Xray 的 chrome / firefox 指纹同时带普通 X25519，走不到这条分支。

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

// firstWriteConn 记下第一次 Write 的内容（客户端的 ClientHello 记录）。
type firstWriteConn struct {
	net.Conn
	once  sync.Once
	first []byte
}

func (c *firstWriteConn) Write(p []byte) (int, error) {
	c.once.Do(func() { c.first = append([]byte(nil), p...) })
	return c.Conn.Write(p)
}

// mlkemTestTarget 起一个标准库 TLS 1.3 目标站，返回地址。
func mlkemTestTarget(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"reality.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := stdtls.Listen("tcp", "127.0.0.1:0", &stdtls.Config{
		MinVersion:   stdtls.VersionTLS13,
		Certificates: []stdtls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestServerHandoffAuthenticatesHybridOnlyKeyShare(t *testing.T) {
	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shortID := [8]byte{0x70, 0x71, 0x72, 0x73}
	serverConfig := &Config{
		DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		Type:                   "tcp",
		Dest:                   mlkemTestTarget(t),
		ServerNames:            map[string]bool{"reality.test": true},
		PrivateKey:             serverKey.Bytes(),
		ShortIds:               map[[8]byte]bool{shortID: true},
		SessionTicketsDisabled: true,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	type serverResult struct {
		shortID [8]byte
		err     error
	}
	serverDone := make(chan serverResult, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			serverDone <- serverResult{err: err}
			return
		}
		_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
		conn, err := ServerHandoff(context.Background(), raw, serverConfig)
		if err != nil {
			_ = raw.Close()
			serverDone <- serverResult{err: err}
			return
		}
		defer conn.Close()
		_, err = io.Copy(conn, conn) // 回显，客户端关写之后结束
		serverDone <- serverResult{shortID: conn.ClientShortId, err: err}
	}()

	raw, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &firstWriteConn{Conn: raw}
	client := Client(recorder, &Config{
		ServerName:             "reality.test",
		PublicKey:              serverKey.PublicKey().Bytes(),
		ShortId:                shortID[:4],
		MinVersion:             VersionTLS13,
		CurvePreferences:       []CurveID{X25519MLKEM768},
		SessionTicketsDisabled: true,
	})
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	if err := client.Handshake(); err != nil {
		t.Fatalf("只带混合 key share 的 REALITY 握手失败: %v", err)
	}

	// 先确认这次确实只发了混合 key share，否则用例测的就不是这条分支。
	record := recorder.first
	if len(record) < recordHeaderLen || recordType(record[0]) != recordTypeHandshake {
		t.Fatalf("第一条记录不是握手记录: % x", record[:min(len(record), 8)])
	}
	hello := new(clientHelloMsg)
	if !hello.unmarshal(record[recordHeaderLen:]) {
		t.Fatal("解不出客户端发出的 ClientHello")
	}
	if len(hello.keyShares) != 1 || hello.keyShares[0].group != X25519MLKEM768 {
		groups := make([]CurveID, 0, len(hello.keyShares))
		for _, ks := range hello.keyShares {
			groups = append(groups, ks.group)
		}
		t.Fatalf("ClientHello 的 key share 应只有 X25519MLKEM768，实际 %v", groups)
	}

	if got := client.ConnectionState().CurveID; got != X25519MLKEM768 {
		t.Fatalf("协商出的组 = %v，应为 X25519MLKEM768", got)
	}
	payload := []byte("pandora-reality-mlkem")
	if _, err := client.Write(payload); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(client, got); err != nil {
		t.Fatalf("握手后读回显: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("回显 = %q", got)
	}
	_ = client.CloseWrite()

	select {
	case res := <-serverDone:
		if res.err != nil {
			t.Fatalf("服务端: %v", res.err)
		}
		if res.shortID != shortID {
			t.Fatalf("服务端认出的 shortId = %x，应为 %x", res.shortID, shortID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("服务端没有结束")
	}
}
