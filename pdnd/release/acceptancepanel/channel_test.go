package main

// WebSocket / HTTPS 通道对打节点端：gRPC 地址不通时经 HTTPS 接入，再分别在 WebSocket、长轮询上跑完整会话，
// Welcome 带的通道优先序落到节点端。

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	nodepanel "github.com/aegispanel/nodeagent/panel"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// startPanelWithChannel 同时起 gRPC 与通道监听；返回两个地址。
func startPanelWithChannel(t *testing.T, order []string) (*fakePanel, string, string) {
	t.Helper()
	p, err := newFakePanel(options{
		serverName: "127.0.0.1", nodePort: 18444, token: testToken,
		statePath: filepath.Join(t.TempDir(), "state.json"), transportOrder: order,
	})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	clis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.serve(lis) }()
	go func() { _ = p.serveChannel(clis, "127.0.0.1") }()
	t.Cleanup(func() { _ = lis.Close(); _ = clis.Close() })
	return p, lis.Addr().String(), clis.Addr().String()
}

// deadAddr 是一个没人听的回环地址（拿到端口就关掉）。
func deadAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func TestChannelsAgainstNodeClient(t *testing.T) {
	for _, kind := range []nodepanel.Transport{nodepanel.TransportWebSocket, nodepanel.TransportHTTPS} {
		t.Run(string(kind), func(t *testing.T) {
			p, grpcAddr, chAddr := startPanelWithChannel(t, []string{string(kind), "grpc"})
			channels := []nodepanel.Channel{{Kind: nodepanel.TransportWebSocket, Address: chAddr}, {Kind: nodepanel.TransportHTTPS, Address: chAddr}}

			// gRPC 不通：经备用通道接入
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			id, err := nodepanel.Enroll(ctx, nodepanel.EnrollOptions{
				Panel: deadAddr(t), Channels: []nodepanel.Channel{{Kind: kind, Address: chAddr}},
				CAFingerprint: p.caFingerprint(), Token: testToken, Dir: t.TempDir(), AgentVersion: "test", Timeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			if id.ServerID() != p.serverID {
				t.Fatalf("server_id = %s", id.ServerID())
			}

			policy := filepath.Join(t.TempDir(), "transport.json")
			sess, err := nodepanel.NewSession(nodepanel.SessionOptions{
				Address: grpcAddr, Channels: channels, Identity: id, AgentVersion: "test", PolicyFile: policy,
				TransportOrder: []nodepanel.Transport{kind},
				Applied:        func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil },
				Logger:         slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatal(err)
			}
			rctx, rcancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { _ = sess.Run(rctx); close(done) }()
			t.Cleanup(func() { rcancel(); <-done })

			nextEvent(t, sess, nodepanel.EventWelcome)
			cfg := nextEvent(t, sess, nodepanel.EventConfig).Config
			nc := cfg.GetNodes()[0]
			nextEvent(t, sess, nodepanel.EventUsersFull)
			if !sess.SendHeartbeat(&nodev1.Heartbeat{Metrics: &nodev1.HostMetrics{CpuBp: 1},
				Nodes: []*nodev1.NodeRuntime{{NodeId: nc.GetNodeId(), Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING}}}) {
				t.Fatal("心跳没发出去")
			}
			if !sess.SendTraffic(&nodev1.TrafficReport{ReportId: "c1"}) {
				t.Fatal("流量没发出去")
			}
			if ack := nextEvent(t, sess, nodepanel.EventTrafficAck); ack.ReportID != "c1" {
				t.Fatalf("ack = %q", ack.ReportID)
			}
			s := waitState(t, p, "通道会话的心跳与流量", func(s State) bool {
				return s.HeartbeatsWithMetrics >= 1 && s.TrafficReports >= 1
			})
			if s.Transports[string(kind)] < 1 || s.Transports["grpc"] != 0 || s.BadClientCerts != 0 || s.MissingRequestIDs != 0 {
				t.Fatalf("状态不对：%+v", s)
			}
			// Welcome 的优先序已落盘
			if sess.Transport() != kind {
				t.Fatalf("在用通道 %s", sess.Transport())
			}
			if _, err := nodepanel.NewSession(nodepanel.SessionOptions{Address: grpcAddr, Channels: channels, Identity: id, PolicyFile: policy,
				Applied: func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil }}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
