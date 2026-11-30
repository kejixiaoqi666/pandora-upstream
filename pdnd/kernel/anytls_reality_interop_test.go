//go:build interop

package kernel

// sing-anytls 客户端经 REALITY 连原生 AnyTLS。和其它 AnyTLS 客户端门一样不进 race 套件
// （sing-anytls 客户端自带数据竞争，见 anytls_client_interop_test.go）。

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	anytls "github.com/anytls/sing-anytls"
	"github.com/anytls/sing-anytls/util"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
	xnet "github.com/xtls/xray-core/common/net"
	xrayreality "github.com/xtls/xray-core/transport/internet/reality"
)

func TestAnyTLSRealityNativeClient(t *testing.T) {
	adapter, port, key, shortID, _, _ := startAnyTLSReality(t)
	dialOut := func(ctx context.Context) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return nil, err
		}
		client, err := xrayreality.UClient(raw, &xrayreality.Config{Fingerprint: "chrome", ServerName: "example.com", PublicKey: key.PublicKey().Bytes(), ShortId: shortID[:]}, ctx, xnet.TCPDestination(xnet.ParseAddress("127.0.0.1"), xnet.Port(443)))
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		return client, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := anytls.NewClient(ctx, anytls.ClientConfig{Password: "anytls-reality-secret", DialOut: util.DialOutFunc(dialOut), Logger: logger.NOP()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	tcp, err := client.CreateProxy(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tcp.Write([]byte("anytls-reality-tcp")); err != nil {
		t.Fatal(err)
	}
	_ = tcp.SetReadDeadline(time.Now().Add(3 * time.Second))
	got := make([]byte, len("anytls-reality-tcp"))
	if _, err := io.ReadFull(tcp, got); err != nil || string(got) != "anytls-reality-tcp" {
		t.Fatalf("TCP echo=%q err=%v", got, err)
	}
	_ = tcp.Close()

	proxy, err := client.CreateProxy(ctx, M.Socksaddr{Fqdn: uot.MagicAddress})
	if err != nil {
		t.Fatal(err)
	}
	uotConn, err := (&uot.Client{Version: uot.Version}).DialConn(proxy, false, M.ParseSocksaddr("127.0.0.1:53"))
	if err != nil {
		t.Fatal(err)
	}
	defer uotConn.Close()
	if _, err := uotConn.WriteTo([]byte("anytls-reality-uot"), M.ParseSocksaddr("127.0.0.1:53")); err != nil {
		t.Fatal(err)
	}
	_ = uotConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, _, err := uotConn.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "anytls-reality-uot" {
		t.Fatalf("UoT UDP echo=%q err=%v", buf[:n], err)
	}
	traffic, err := adapter.SnapshotTraffic()
	if err != nil || len(traffic) == 0 || traffic[0].ID != 88 || traffic[0].Upload == 0 || traffic[0].Download == 0 {
		t.Fatalf("traffic=%+v err=%v", traffic, err)
	}

	wrong, err := anytls.NewClient(ctx, anytls.ClientConfig{Password: "wrong-secret", DialOut: util.DialOutFunc(dialOut), Logger: logger.NOP()})
	if err != nil {
		t.Fatal(err)
	}
	wrongConn, wrongErr := wrong.CreateProxy(ctx, M.ParseSocksaddr("echo.test:80"))
	if wrongErr == nil {
		_ = wrongConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = wrongConn.Write([]byte("force-auth"))
		probe := make([]byte, 1)
		_, wrongErr = wrongConn.Read(probe)
		_ = wrongConn.Close()
	}
	_ = wrong.Close()
	if wrongErr == nil {
		t.Fatal("wrong AnyTLS password unexpectedly authenticated over REALITY")
	}
}
