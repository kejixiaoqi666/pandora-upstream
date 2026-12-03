package kernel

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	mieruclient "github.com/enfein/mieru/v3/apis/client"
	mierupb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"google.golang.org/protobuf/proto"
)

// 入口链式组的前置测量：同一个 Mieru 入站放 N 个账号时，新连接的建连耗时。
// 冷连接 = 来源缓存里没有这个用户（换一个用户首连，要全量试探）；热连接 = 同一来源同一用户复连。
// 只在 PANDORA_MIERU_SCALE=1 时跑，默认跳过，不进常规门禁。
func TestMieruScaleHandshake(t *testing.T) {
	if os.Getenv("PANDORA_MIERU_SCALE") == "" {
		t.Skip("设 PANDORA_MIERU_SCALE=1 才跑账号规模测量")
	}
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, acceptErr := echo.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	for _, n := range []int{1, 1000, 5000, 10000} {
		measureMieruScale(t, n, echo.Addr())
	}
}

func measureMieruScale(t *testing.T, n int, echoAddr net.Addr) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "mieru", Tag: fmt.Sprintf("scale-%d", n), Listen: "127.0.0.1", Port: port, Raw: map[string]any{"transport": "tcp"}}}
	adapterValue, err := newMieruAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := adapterValue.(*mieruAdapter)
	if err := adapter.Start(context.Background(), spec, AdapterHooks{DataPlane: &vlessTestPlane{target: socksAddr(echoAddr)}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()

	users := make([]core.User, n)
	for i := range users {
		users[i] = core.User{ID: int64(i + 1), UUID: fmt.Sprintf("scale-user-%06d-0123456789abcdef", i)}
	}
	t0 := time.Now()
	if err := adapter.AddUsers(users); err != nil {
		t.Fatal(err)
	}
	loadCost := time.Since(t0)

	dial := func(user string) time.Duration {
		client := mieruclient.NewClient()
		profile := &mierupb.ClientProfile{
			ProfileName: proto.String("scale"),
			User:        &mierupb.User{Name: proto.String(user), Password: proto.String(user)},
			Servers: []*mierupb.ServerEndpoint{{
				IpAddress:    proto.String("127.0.0.1"),
				PortBindings: []*mierupb.PortBinding{{Port: proto.Int32(int32(port)), Protocol: mierupb.TransportProtocol_TCP.Enum()}},
			}},
		}
		if err := client.Store(&mieruclient.ClientConfig{Profile: profile}); err != nil {
			t.Fatal(err)
		}
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = client.Stop() }()
		start := time.Now()
		conn, err := client.DialContext(context.Background(), echoAddr)
		if err != nil {
			t.Fatalf("n=%d user=%s: %v", n, user, err)
		}
		defer conn.Close()
		if _, err := conn.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}

	// 冷：每次换一个没连过的用户，取排在后面的（试探次数最多）
	var cold []time.Duration
	for i := 0; i < 6 && i < n; i++ {
		cold = append(cold, dial(users[n-1-i].UUID))
	}
	// 热：同一用户连续复连，来源缓存应命中
	var warm []time.Duration
	hot := users[n-1].UUID
	for i := 0; i < 6; i++ {
		warm = append(warm, dial(hot))
	}
	t.Logf("账号数=%d 载入用户耗时=%v 冷连接中位=%v 最大=%v 热连接中位=%v 最大=%v",
		n, loadCost.Round(time.Millisecond), median(cold), maxDur(cold), median(warm), maxDur(warm))
}

func median(d []time.Duration) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2].Round(100 * time.Microsecond)
}

func maxDur(d []time.Duration) time.Duration {
	var m time.Duration
	for _, v := range d {
		if v > m {
			m = v
		}
	}
	return m.Round(100 * time.Microsecond)
}
