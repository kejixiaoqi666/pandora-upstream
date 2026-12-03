package node

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/panel"
)

// socksUDPSend 经 SOCKS5 UDP ASSOCIATE（凭据同时作用户名与口令）向 host:port 发一个数据报；控制连接由调用方关。
func socksUDPSend(t *testing.T, port int, credential, host string, targetPort int, payload []byte) net.Conn {
	t.Helper()
	conn := dialInbound(t, port)
	t.Cleanup(func() { _ = conn.Close() })
	auth := []byte{5, 1, 2, 1, byte(len(credential))}
	auth = append(auth, credential...)
	auth = append(auth, byte(len(credential)))
	auth = append(auth, credential...)
	reply := make([]byte, 4)
	if _, err := conn.Write(auth); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, reply); err != nil || reply[1] != 2 || reply[3] != 0 {
		t.Fatalf("SOCKS5 认证失败：%v %v", reply, err)
	}
	if _, err := conn.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 10)
	if _, err := io.ReadFull(conn, head); err != nil || head[1] != 0 {
		t.Fatal(errors.Join(errors.New("SOCKS5 UDP ASSOCIATE 失败"), err))
	}
	assoc := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(head[8:10]))}
	client, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	packet := append([]byte{0, 0, 0, 3, byte(len(host))}, host...)
	packet = binary.BigEndian.AppendUint16(packet, uint16(targetPort))
	if _, err := client.WriteToUDP(append(packet, payload...), assoc); err != nil {
		t.Fatal(err)
	}
	return conn
}

// UDP 也计审计命中：经 SOCKS5 UDP 发往审计规则拦截的域名，节点上报里有这个账号的一次命中。
// 守的是 ListenUDP 那一处的计数接线（TCP 由 TestAuditHitsReportedThroughRealKernel 守）。
func TestAuditHitsCountUDPThroughRealKernel(t *testing.T) {
	ts, al, port, _ := newAuditKernelServer(t, panel.FeatureAudit)
	socksUDPSend(t, port, auditUserB, "localhost", 5353, []byte("q"))
	deadline := time.Now().Add(3 * time.Second)
	for len(al.got()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		ts.report()
	}
	got := al.got()
	if len(got) != 1 {
		t.Fatalf("UDP 命中审计规则后应上报 1 份，实际 %d 份", len(got))
	}
	if h := hitsOf(got[0]); len(h) != 1 || h[[2]int64{2, 7}] != 1 {
		t.Fatalf("UDP 命中应记账号 2、编号 7 一次：%+v", got[0].Hits)
	}
}
