package kernel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	"github.com/gofrs/uuid/v5"
	tuic "github.com/sagernet/sing-quic/tuic"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
)

func TestTUICValidateRejectsAmbiguousTransportAndAuth(t *testing.T) {
	a := &tuicAdapter{}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "tuic", Port: 443, Raw: map[string]any{
		"cert_path": "cert", "key_path": "key", "network": "tcp",
	}}}
	if err := a.Validate(spec); err == nil {
		t.Fatal("TUIC TCP transport accepted")
	}
	spec.Config.Raw["network"] = "udp"
	spec.Config.Raw["congestion_control"] = "reno"
	if err := a.Validate(spec); err == nil {
		t.Fatal("unknown TUIC congestion control accepted")
	}
	spec.Config.Raw["congestion_control"] = "cubic"
	spec.Config.Raw["zero_rtt"] = "yes"
	if err := a.Validate(spec); err == nil {
		t.Fatal("non-boolean TUIC zero_rtt accepted")
	}
}

func TestTUICNativeClientTCPUDPAndAuth(t *testing.T) {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := reservePort(t)

	const userID = "5d6f0a52-6ae1-4e8e-91b3-1f269c8f5c7a"
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "tuic", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath, "network": "udp",
	}}}
	adapter, err := newTUICAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if err := adapter.AddUsers([]core.User{{ID: 77, UUID: userID}}); err != nil {
		t.Fatal(err)
	}
	parsed, err := uuid.FromString(userID)
	if err != nil {
		t.Fatal(err)
	}
	direct := outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil)
	client, err := tuic.NewClient(tuic.ClientOptions{
		Context: ctx, Dialer: direct, ServerAddress: M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port)),
		TLSConfig: &hysteria2TLSConfig{std: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost", NextProtos: []string{"h3"}}},
		UUID:      [16]byte(parsed), Password: userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseWithError(nil) }()

	tcp, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tcp.Write([]byte("tuic-tcp")); err != nil {
		t.Fatal(err)
	}
	_ = tcp.SetReadDeadline(time.Now().Add(3 * time.Second))
	got := make([]byte, len("tuic-tcp"))
	if _, err := io.ReadFull(tcp, got); err != nil || string(got) != "tuic-tcp" {
		t.Fatalf("TCP echo=%q err=%v", got, err)
	}
	_ = tcp.Close()

	udp, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	if _, err := udp.WriteTo([]byte("tuic-udp"), M.ParseSocksaddr("127.0.0.1:53")); err != nil {
		t.Fatal(err)
	}
	_ = udp.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64)
	n, _, err := udp.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "tuic-udp" {
		t.Fatalf("UDP echo=%q err=%v", buf[:n], err)
	}
	traffic := waitTraffic(t, adapter.SnapshotTraffic, bothWays(77))
	if len(traffic) == 0 || traffic[0].ID != 77 || traffic[0].Upload == 0 || traffic[0].Download == 0 {
		t.Fatalf("traffic=%+v", traffic)
	}

	wrong, err := tuic.NewClient(tuic.ClientOptions{
		Context: ctx, Dialer: direct, ServerAddress: M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port)),
		TLSConfig: &hysteria2TLSConfig{std: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost", NextProtos: []string{"h3"}}},
		UUID:      [16]byte(parsed), Password: "wrong-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	wrongCtx, wrongCancel := context.WithTimeout(ctx, 2*time.Second)
	wrongConn, wrongErr := wrong.DialConn(wrongCtx, M.ParseSocksaddr("echo.test:80"))
	if wrongErr == nil {
		_ = wrongConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = wrongConn.Write([]byte("force-auth"))
		probe := make([]byte, 1)
		_, wrongErr = wrongConn.Read(probe)
		_ = wrongConn.Close()
	}
	wrongCancel()
	_ = wrong.CloseWithError(nil)
	if wrongErr == nil {
		t.Fatal("wrong TUIC password unexpectedly authenticated")
	}
}

// tuicMetaPlane 记下每次建 UDP 上游时的 meta 与目标，上游是回显（hysteriaEchoPlane）。
type tuicMetaPlane struct {
	hysteriaEchoPlane
	listens chan route.Meta
}

func (p *tuicMetaPlane) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	meta.Domain = destination.String() // 借 Domain 带回目标参数，用例一起比
	p.listens <- meta
	return p.hysteriaEchoPlane.ListenUDP(ctx, meta, destination)
}

// TUIC 只有首片带地址，后续分片的地址是空的：会话由先到的后续分片开出时，sing-quic 交来的目标为空。
// 这时要按会话里第一个完整的包的目标选出站、建上游、记留证，那个包照常转发；不能按空目标建
// （按空目标选的出站会让发往真实目标的包被逐包复查丢掉，留证也记不到目标）。
func TestTUICUDPSessionOpenedWithoutDestinationUsesFirstPacket(t *testing.T) {
	plane := &tuicMetaPlane{listens: make(chan route.Meta, 4)}
	a := &tuicAdapter{users: make(map[string]int), active: make(map[net.Conn]struct{}), plane: plane}
	if err := a.AddUsers([]core.User{{ID: 7301, UUID: "0c3a7c1e-3f1b-4f7a-9a51-6a0f2b7c1d31"}}); err != nil {
		t.Fatal(err)
	}
	conn := newSingMuxFakePacketConn()
	defer conn.Close()
	source := M.ParseSocksaddr("198.51.100.7:40000")
	go a.NewPacketConnectionEx(auth.ContextWithUser(context.Background(), 0), conn, source, M.Socksaddr{}, nil)

	dest := M.ParseSocksaddr("203.0.113.5:443")
	conn.in <- singMuxFakePacket{dest: dest, data: []byte("first")}
	select {
	case meta := <-plane.listens:
		if meta.Domain != dest.String() || meta.IP != dest.Addr || meta.Port != dest.Port {
			t.Fatalf("建上游的目标 = %q，meta.IP = %v，meta.Port = %d，期望都是首包目标 %s", meta.Domain, meta.IP, meta.Port, dest)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等不到建上游")
	}
	select {
	case got := <-conn.out:
		if string(got) != "first" {
			t.Fatalf("回显 %q，期望首包 first", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("首包没有转发出去")
	}
}
