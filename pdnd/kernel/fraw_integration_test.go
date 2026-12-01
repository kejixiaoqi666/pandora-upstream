package kernel

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"
)

type frawTestDialer struct{ network transport.Net }

func (d frawTestDialer) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, dest.String())
}
func (d frawTestDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return net.ListenPacket("udp", "127.0.0.1:0")
}
func (d frawTestDialer) FrawNetwork() (transport.Net, error) { return d.network, nil }

type frawTestClient interface {
	DialTCP(context.Context, M.Socksaddr) (net.Conn, error)
	ListenUDP(context.Context, M.Socksaddr) (net.PacketConn, error)
	Close() error
}

func TestFrawRealTCPUDPRevocation(t *testing.T) {
	for _, mode := range []string{"peer", "preshared", "preshared-http", "outbound", "websocket", "import-mihomo-https", "import-singbox-websocket", "media-outbound", "media-websocket"} {
		t.Run(mode, func(t *testing.T) { runFrawRealTCPUDP(t, mode) })
	}
}

func runFrawRealTCPUDP(t *testing.T, mode string) {
	// media-* 两端都走媒体模式：SDP 只有 VP8 视频，代理字节在 SRTP 载荷里（docs/protocols/fraw.md 5.2）。
	media := strings.HasPrefix(mode, "media-")
	mode = strings.TrimPrefix(mode, "media-")
	wireMode := "datachannel"
	if media {
		wireMode = "media"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig := testXHTTPServerTLSConfig(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	spec := InboundSpec{Config: core.InboundConfig{Tag: "public-fraw-fixture", Protocol: "fraw", Port: 443, Raw: map[string]any{"mode": wireMode}}}
	value, err := newFrawAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := value.(*frawAdapter)
	if err := adapter.AddUsers([]core.User{{ID: 9911, UUID: "public-password-fixture"}}); err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	recorder := newConnErrorRecorder()
	if err := adapter.startOn(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}, OnConnError: recorder.hook}, listener, network, allow, allow); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	roots := x509.NewCertPool()
	cert, err := x509.ParseCertificate(tlsConfig.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}, Proxy: nil}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	var client frawTestClient
	if mode == "preshared" {
		client = connectFrawPreshared(t, ctx, adapter, network, "9911", "public-password-fixture")
	} else if mode != "peer" {
		signaling := "https"
		if mode == "websocket" || mode == "import-singbox-websocket" {
			signaling = "websocket"
		}
		if mode == "preshared-http" {
			signaling = "preshared"
		}
		pin := sha256.Sum256(tlsConfig.Certificates[0].Certificate[0])
		settings := map[string]any{
			"endpoint": "https://" + listener.Addr().String(), "user": "9911", "password": "public-password-fixture", "signaling": signaling,
			"certificate_sha256": hex.EncodeToString(pin[:]), "candidate_ips": []string{"127.0.0.1"}, "local_candidate_ips": []string{"127.0.0.1"}, "mode": wireMode, "wire_version": 1,
		}
		// import-* 先把 settings 经订阅导入还原。
		format := map[string]string{"import-mihomo-https": "mihomo", "import-singbox-websocket": "sing-box"}[mode]
		client, err = outbound.New(outbound.Options{Type: "fraw", Tag: "fixture", Dialer: frawTestDialer{network}, Settings: importedSettings(t, "fraw", settings, format)})
		if err != nil {
			t.Fatal(err)
		}
	} else {
		peer, peerErr := frawwire.NewPeer(ctx, frawwire.PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow})
		if peerErr != nil {
			t.Fatal(peerErr)
		}
		client = peer
		offer, err := peer.Offer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := frawwire.ExchangeSignal(ctx, httpClient, "https://"+listener.Addr().String(), "9911", "public-password-fixture", offer)
		if err != nil {
			t.Fatal(err)
		}
		if err := peer.ApplyAnswer(answer); err != nil {
			t.Fatal(err)
		}
	}
	defer client.Close()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		c, err := target.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		b, err := io.ReadAll(c)
		if err == nil {
			_, _ = c.Write(append([]byte("reply:"), b...))
		}
	}()
	c, err := client.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "upload"); err != nil {
		t.Fatal(err)
	}
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(c)
	_ = c.Close()
	if err != nil || string(b) != "reply:upload" {
		t.Fatalf("TCP=%q err=%v", b, err)
	}
	refused, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedAddr := refused.Addr().String()
	_ = refused.Close()
	if c, err := client.DialTCP(ctx, M.ParseSocksaddr(refusedAddr)); err == nil {
		_ = c.Close()
		t.Fatal("目标拒绝仍报告成功")
	}
	recorder.wait(t, "fraw", StageSession, "")
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	go func() {
		b := make([]byte, 4096)
		for {
			n, addr, err := udp.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = udp.WriteTo(b[:n], addr)
		}
	}()
	pc, err := client.ListenUDP(ctx, M.ParseSocksaddr(udp.LocalAddr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	_ = pc.SetDeadline(time.Now().Add(5 * time.Second))
	for _, size := range []int{64, 1200, 3000} {
		payload := make([]byte, size)
		copy(payload, strconv.Itoa(size))
		if n, err := pc.WriteTo(payload, udp.LocalAddr()); err != nil || n != len(payload) {
			t.Fatalf("UDP写=%d err=%v", n, err)
		}
		b := make([]byte, 4096)
		n, source, err := pc.ReadFrom(b)
		if err != nil || string(b[:n]) != string(payload) || source.String() != udp.LocalAddr().String() {
			t.Fatalf("UDP=%d source=%v err=%v", n, source, err)
		}
	}
	// 客户端正常结束一条 UDP 关联，不算入站失败（跨机浸泡时每条关联结束都记一条 closed pipe）。
	recorder.quiet(t, 500*time.Millisecond, func() {
		extra, err := client.ListenUDP(ctx, M.ParseSocksaddr(udp.LocalAddr().String()))
		if err != nil {
			t.Fatal(err)
		}
		_ = extra.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := extra.WriteTo([]byte("bye"), udp.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if _, _, err := extra.ReadFrom(make([]byte, 64)); err != nil {
			t.Fatal(err)
		}
		_ = extra.Close()
	})
	enough := func(tr []core.UserTraffic) bool {
		return len(tr) == 1 && tr[0].Upload >= 4264 && tr[0].Download >= 4264
	}
	if traffic := waitTraffic(t, adapter.SnapshotTraffic, enough); !enough(traffic) {
		t.Fatalf("流量=%v", traffic)
	}
	if len(adapter.OnlineIPs()[9911]) != 1 {
		t.Fatal("设备计数未归并")
	}
	if err := adapter.DelUsers([]string{"public-password-fixture"}); err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := pc.ReadFrom(make([]byte, 4096)); err == nil {
		t.Fatal("撤销后仍可收包")
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal("撤销仅等到超时，未关闭通道")
	}
	if err := adapter.Close(); err != nil {
		t.Fatal(err)
	}
	if liveSessionsOf(adapter) != 0 || len(adapter.OnlineIPs()) != 0 {
		t.Fatal("关闭后仍遗留会话或在线设备")
	}
}
