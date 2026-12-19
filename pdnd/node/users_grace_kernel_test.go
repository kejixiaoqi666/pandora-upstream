package node

import (
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// 面板按服务器换代理身份带宽限时（panel 迁移 00239），没选的服务器上一份订阅同时有两个名单项：
// 主用户号配新凭据、宽限用户号配旧凭据。节点端照常把它们当两个用户：宽限期里新旧都能连；
// 到期面板只撤宽限用户号，旧凭据的连接断开、再也连不上，已换到新凭据的连接不受牵连。
func TestGraceCredentialRemovalKeepsNewConnectionsOnRealKernel(t *testing.T) {
	outbound.SetBlockPrivateDestinations(false)
	t.Cleanup(func() { outbound.SetBlockPrivateDestinations(true) })
	forms := []struct {
		name, protocol string
		dial           tunnelDialer
	}{
		{"UUID 型（vless）", "vless", dialVLESSTunnel},
		{"口令型（socks）", "socks", dialSOCKSTunnel},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			const (
				mainID  = int64(7)
				graceID = int64(10007)
				oldCred = "6f1e0c1a-2b3d-4c5e-8f70-000000000011"
				newCred = "6f1e0c1a-2b3d-4c5e-8f70-000000000012"
			)
			echo := startEchoServer(t)
			kernel := newNativeKernel(t)
			ts := newTestServer(t, kernel, "")
			ts.welcome()
			n := ts.newNode("9", form.protocol)
			ts.nodes["9"] = n
			ts.order = []string{"9"}
			port := reservePort(t)
			if err := kernel.AddInbound(&core.InboundConfig{Tag: n.tag, Protocol: form.protocol, Listen: "127.0.0.1", Port: port}); err != nil {
				t.Fatal(err)
			}
			n.started = true
			if err := n.applyUsers([]core.User{{ID: mainID, UUID: oldCred}}); err != nil {
				t.Fatal(err)
			}
			n.userVersion = "v1"
			staleTunnel := mustTunnel(t, form.dial, port, oldCred, echo)

			// 换身份：主用户号换新凭据，旧凭据挪到宽限用户号上
			ts.usersDelta("9", "v1", "v2", []*nodev1.User{protoUser(mainID, newCred), protoUser(graceID, oldCred)})
			if n.userVersion != "v2" {
				t.Fatalf("宽限增量没应用（userVersion=%q）", n.userVersion)
			}
			freshTunnel := mustTunnel(t, form.dial, port, newCred, echo)
			graceTunnel := mustTunnel(t, form.dial, port, oldCred, echo)

			// 宽限到期：只撤宽限用户号
			ts.usersDelta("9", "v2", "v3", nil, graceID)
			if n.userVersion != "v3" {
				t.Fatalf("到期增量没应用（userVersion=%q）", n.userVersion)
			}
			if !tunnelClosed(graceTunnel, 3*time.Second) {
				t.Fatal("宽限到期后旧凭据的连接还在")
			}
			if conn, err := form.dial(t, port, oldCred, echo); err == nil {
				_ = conn.Close()
				t.Fatal("宽限到期后旧凭据还能握手")
			}
			if !tunnelEchoes(freshTunnel) {
				t.Fatal("撤宽限用户号时断了新凭据的连接")
			}
			_ = staleTunnel.Close()
			_ = freshTunnel.Close()
		})
	}
}
