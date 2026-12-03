package kernel

// 入口链式（mieru 入口）端到端：一个 mieru 入口、两个 SS2022 落地。
// 同一个人的本人账号与两个别名账号（同 ID、不同凭据、带编号）连同一个入口端口，
// 别名按 chain_code 路由走各自的 SS2022 出站到对应落地，本人账号走直连；用量都记在同一个 ID 名下。

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	mieruclient "github.com/enfein/mieru/v3/apis/client"
	mierupb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"google.golang.org/protobuf/proto"
)

// startNamedEcho 起一个先发自己名字、再回声的服务。
func startNamedEcho(t *testing.T, name string) net.Addr {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Write([]byte(name))
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return l.Addr()
}

func TestMieruEntryChainsToLandingsByAlias(t *testing.T) {
	allowLoopbackTargets(t)
	const method = "2022-blake3-aes-256-gcm"
	const person = int64(5)

	// 两个落地：SS2022 监听，只认链路服务账号，落地数据面固定到各自的回声。
	type landing struct {
		name     string
		adapter  *ss2022Adapter
		password string
	}
	var lands []landing
	for i, name := range []string{"land-a", "land-b"} {
		echo := startNamedEcho(t, name)
		svc := core.User{ID: -1, UUID: "link-service-account-" + name}
		a := startSS2022Adapter(t, method, &vlessTestPlane{target: socksAddr(echo)}, nil, svc)
		psks := ss2022TestClientPSKs(a, svc.UUID)
		lands = append(lands, landing{name: name, adapter: a,
			password: base64.StdEncoding.EncodeToString(psks[0]) + ":" + base64.StdEncoding.EncodeToString(psks[1])})
		_ = i
	}

	// 入口：mieru，本人账号 + 每个成员一个别名账号。
	directEcho := startNamedEcho(t, "direct")
	entry := newTestNativeCore(t)
	port := reserveTCPPort(t)
	cfg := &core.InboundConfig{Tag: "entry", Protocol: "mieru", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"transport": "tcp"}}
	routing := &core.Routing{Final: "direct"}
	for i, l := range lands {
		code := i + 1
		tag := "chain-" + string(rune('0'+code))
		routing.Outbounds = append(routing.Outbounds, core.Outbound{Tag: tag, Type: "shadowsocks", Settings: map[string]any{
			"server": "127.0.0.1", "server_port": float64(l.adapter.listener.Addr().(*net.TCPAddr).Port), "method": method, "password": l.password,
		}})
		routing.Routes = append(routing.Routes, core.Route{OutboundTag: tag, Matcher: map[string]any{"chain_code": float64(code)}})
	}
	users := []core.User{
		{ID: person, UUID: "person-base"},
		{ID: person, UUID: "person-alias-1", ChainCode: 1},
		{ID: person, UUID: "person-alias-2", ChainCode: 2},
	}
	if err := entry.ApplyInboundWithUsers(cfg, routing, users); err != nil {
		t.Fatal(err)
	}

	dial := func(cred string) string {
		t.Helper()
		client := mieruclient.NewClient()
		profile := &mierupb.ClientProfile{ProfileName: proto.String("chain-" + cred), User: &mierupb.User{Name: proto.String(cred), Password: proto.String(cred)},
			Servers: []*mierupb.ServerEndpoint{{IpAddress: proto.String("127.0.0.1"), PortBindings: []*mierupb.PortBinding{{Port: proto.Int32(int32(port)), Protocol: mierupb.TransportProtocol_TCP.Enum()}}}}}
		if err := client.Store(&mieruclient.ClientConfig{Profile: profile}); err != nil {
			t.Fatal(err)
		}
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Stop() })
		conn, err := client.DialContext(context.Background(), directEcho)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 16)
		n, err := io.ReadAtLeast(conn, buf, 6)
		if err != nil {
			t.Fatalf("%s 读不到落地标识：%v", cred, err)
		}
		return string(buf[:n])
	}

	for cred, want := range map[string]string{"person-base": "direct", "person-alias-1": "land-a", "person-alias-2": "land-b"} {
		if got := dial(cred); len(got) < len(want) || got[:len(want)] != want {
			t.Fatalf("%s 应到 %s，得到 %q", cred, want, got)
		}
	}

	// 三条连接的用量都记在同一个 ID 名下，按成员编号分开（本人 0、别名 1、2；面板按成员倍率计费）；落地只记服务账号（不计入人）。
	traffic := waitTraffic(t, func() ([]core.UserTraffic, error) { return entry.GetTraffic("entry") }, func(sum []core.UserTraffic) bool {
		seen := map[int]bool{}
		for _, u := range sum {
			seen[u.ChainCode] = seen[u.ChainCode] || u.Upload+u.Download > 0
		}
		return seen[0] && seen[1] && seen[2]
	})
	byCode := map[int]int64{}
	for _, u := range traffic {
		if u.ID != person {
			t.Fatalf("用量应只记在 ID %d 名下：%+v", person, traffic)
		}
		byCode[u.ChainCode] += u.Upload + u.Download
	}
	if len(traffic) != 3 || byCode[0] == 0 || byCode[1] == 0 || byCode[2] == 0 {
		t.Fatalf("应按成员编号 0、1、2 各一条：%+v", traffic)
	}
}
