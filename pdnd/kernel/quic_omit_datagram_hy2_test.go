package kernel

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"net/http"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/quic-go/quicvarint"

	"github.com/aegispanel/nodeagent/core"
)

// 官方 hysteria 客户端 v2.8.2 起握手时不发 max_datagram_frame_size（上游 697203f；
// v2.11+ 只有关掉 Chrome 模仿时才省略）。服务端不认这种客户端时，以为对端不支持
// DATAGRAM，SendDatagram 报错，UDP 下行全断。服务端照上游设
// AssumePeerMaxDatagramFrameSize（quic-go mod.5）。这里用省略该参数的 quic-go
// 客户端走一遍认证与 UDP 往返。
func TestHysteria2UDPWithClientOmittingMaxDatagramFrameSize(t *testing.T) {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := freeUDPPort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath, "network": "udp",
	}}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if err := adapter.AddUsers([]core.User{{ID: 1, UUID: "pw-omit"}}); err != nil {
		t.Fatal(err)
	}
	tlsConf := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost", NextProtos: []string{http3.NextProtoH3}}
	conn := dialQUICRetry(t, ctx, port, tlsConf, &quic.Config{EnableDatagrams: true, OmitMaxDatagramFrameSize: true})
	defer func() { _ = conn.CloseWithError(0, "") }()

	req, _ := http.NewRequest(http.MethodPost, "https://hysteria/auth", nil)
	req.Header.Set("Hysteria-Auth", "pw-omit")
	req.Header.Set("Hysteria-CC-RX", "0")
	resp, err := (&http3.Transport{}).NewClientConn(conn).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 233 {
		t.Fatalf("认证返回 %d", resp.StatusCode)
	}

	// hy2 UDP 消息：会话号、包号、分片号、分片数、目标（varint 长度 + 文本）、负载。
	payload := []byte("omit-datagram-frame-size")
	destination := "192.0.2.7:53"
	message := binary.BigEndian.AppendUint32(nil, 1)
	message = binary.BigEndian.AppendUint16(message, 0)
	message = append(message, 0, 1)
	message = quicvarint.Append(message, uint64(len(destination)))
	message = append(append(message, destination...), payload...)
	if err := conn.SendDatagram(message); err != nil {
		t.Fatal(err)
	}

	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()
	reply, err := conn.ReceiveDatagram(rctx)
	if err != nil {
		t.Fatalf("等 UDP 回包：%v（服务端没把省略参数的客户端当作支持 DATAGRAM）", err)
	}
	if len(reply) < 8 {
		t.Fatalf("回包太短：%d 字节", len(reply))
	}
	addrLen, n, err := quicvarint.Parse(reply[8:])
	if err != nil {
		t.Fatal(err)
	}
	if got := reply[8+n+int(addrLen):]; !bytes.Equal(got, payload) {
		t.Fatalf("回包负载 %q，期望 %q", got, payload)
	}
}
