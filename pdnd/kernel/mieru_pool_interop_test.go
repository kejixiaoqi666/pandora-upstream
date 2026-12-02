//go:build interop_mihomo

package kernel

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	mieruclient "github.com/enfein/mieru/v3/apis/client"
	pb "github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

func TestNativeMieruANYTwoBackends(t *testing.T) {
	demo := os.Getenv("ANY_TCP_POOL_DEMO")
	if demo == "" {
		t.Skip("需要本机构建的 ANY TCP 转发夹具")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user := uuid.NewString()
	var args []string
	for _, label := range []string{"landing-a", "landing-b"} {
		echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, label) }))
		t.Cleanup(echo.Close)
		port := reserveTCPPort(t)
		spec := InboundSpec{Config: core.InboundConfig{Protocol: "mieru", Tag: label, Port: port, Raw: map[string]any{"transport": "tcp"}}}
		a, err := newMieruAdapter(spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		if err := a.AddUsers([]core.User{{ID: 1, UUID: user}}); err != nil {
			t.Fatal(err)
		}
		if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &vlessTestPlane{target: socksAddr(echo.Listener.Addr())}}); err != nil {
			t.Fatal(err)
		}
		args = append(args, net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	}
	cmd := exec.CommandContext(ctx, demo, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	var port int32
	if _, err := fmt.Fscan(out, &port); err != nil || port < 1 || port > 65535 {
		t.Fatalf("ANY 入口未就绪: %d, %v", port, err)
	}
	// 分开建立两个客户端，避免 Mieru 复用同一条外层 TCP 连接。
	type result struct {
		landing string
		err     error
	}
	probe := func() (string, error) {
		c := mieruclient.NewClient()
		p := &pb.ClientProfile{ProfileName: proto.String("pool-test"), User: &pb.User{Name: &user, Password: &user}, Servers: []*pb.ServerEndpoint{{IpAddress: proto.String("127.0.0.1"), PortBindings: []*pb.PortBinding{{Port: &port, Protocol: pb.TransportProtocol_TCP.Enum()}}}}}
		if err := c.Store(&mieruclient.ClientConfig{Profile: p}); err != nil {
			return "", err
		}
		if err := c.Start(); err != nil {
			return "", err
		}
		defer func() { _ = c.Stop() }()
		transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.DialContext(ctx, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 18080})
		}}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		r, err := client.Get("http://127.0.0.1:18080/")
		if err != nil {
			return "", err
		}
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, 128))
		if r.StatusCode != http.StatusOK {
			return "", fmt.Errorf("HTTP %d", r.StatusCode)
		}
		return strings.TrimSpace(string(body)), err
	}
	results := make(chan result, 2)
	for range 2 {
		go func() { landing, err := probe(); results <- result{landing, err} }()
	}
	seen := map[string]int{}
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Error(r.err)
			continue
		}
		seen[r.landing]++
	}
	if len(seen) != 2 || seen["landing-a"] != 1 || seen["landing-b"] != 1 {
		t.Fatalf("同一入口必须让两次连接分别抵达两个落地: %v", seen)
	}
	t.Logf("同一原生 TCP 入口、相同凭据：%v", seen)
}
