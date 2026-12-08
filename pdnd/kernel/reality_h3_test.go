package kernel

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/transport/xhttp"

	realitytls "github.com/aegispanel/nodeagent/internal/reality"
	realityhttp3 "github.com/aegispanel/nodeagent/internal/realityquic/http3"
)

func TestNativeRealityH3RoundTrip(t *testing.T) {
	var shortID [8]byte
	copy(shortID[:], []byte("pandora1"))
	var observed int
	realityH3RoundTrip(t, shortID, shortID, func(net.Addr, net.Addr, string, [8]byte) { observed++ })
	if observed != 0 {
		t.Fatalf("普通 short_id 不该报：%d", observed)
	}
}

// HTTP/3 REALITY 用专属 short_id（原值前 4 字节 + 码）握手：放行，并把握手 SNI 与 short_id 交给 ObserveShortID。
func TestNativeRealityH3MarkedShortID(t *testing.T) {
	base := [8]byte{0xab, 0x12, 0xcd, 0x34}
	marked := [8]byte{0xab, 0x12, 0xcd, 0x34, 0, 0xc0, 0xff, 0xee}
	type seen struct {
		sni    string
		sid    [8]byte
		remote net.Addr
	}
	got := make(chan seen, 1)
	realityH3RoundTrip(t, base, marked, func(_, remote net.Addr, sni string, sid [8]byte) {
		got <- seen{sni, sid, remote}
	})
	select {
	case g := <-got:
		if g.sni != "localhost" || g.sid != marked || g.remote == nil {
			t.Fatalf("记录：%+v", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("专属 short_id 没报")
	}
}

func realityH3RoundTrip(t *testing.T, serverSID, clientSID [8]byte, observe func(local, remote net.Addr, sni string, shortID [8]byte)) {
	t.Helper()
	targetListener, err := tls.Listen("tcp", "127.0.0.1:0", testXHTTPServerTLSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer targetListener.Close()
	go func() {
		conn, err := targetListener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		if tlsConn, ok := conn.(*tls.Conn); ok {
			_ = tlsConn.Handshake()
		}
	}()

	packet, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	xhttpConfig, err := xhttp.ParseConfig(map[string]any{"path": "/xhttp", "mode": "stream-one"})
	if err != nil {
		t.Fatal(err)
	}
	xsrv := xhttp.Server{Config: xhttpConfig, Handler: func(_ context.Context, session xhttp.Session) error {
		payload, err := io.ReadAll(session.Body)
		if err != nil {
			return err
		}
		_, err = session.Writer.Write(payload)
		return err
	}, ObserveShortID: observe}
	h3Server, err := xsrv.ServeH3Reality(packet, RealityServerConfig{
		Dest:        targetListener.Addr().String(),
		ServerNames: map[string]bool{"localhost": true},
		PrivateKey:  serverKey.Bytes(),
		ShortIDs:    map[[8]byte]bool{serverSID: true},
		MaxTimeDiff: time.Minute,
	}, (&net.Dialer{}).DialContext)
	if err != nil {
		t.Fatal(err)
	}
	defer h3Server.Close()

	clientTLS := &realitytls.Config{
		ServerName:         "localhost",
		PublicKey:          serverKey.PublicKey().Bytes(),
		ShortId:            clientSID[:],
		InsecureSkipVerify: true,
	}
	transport := &realityhttp3.Transport{TLSClientConfig: clientTLS}
	defer transport.Close()
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+packet.LocalAddr().String()+"/xhttp/session-h3/1/", strings.NewReader("hello-reality-h3"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 3 || resp.StatusCode != http.StatusOK || string(body) != "hello-reality-h3" {
		t.Fatalf("proto=%s code=%d body=%q", resp.Proto, resp.StatusCode, body)
	}
}
