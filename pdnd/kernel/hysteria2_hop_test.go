package kernel

import (
	"net"
	"reflect"
	"testing"
	"time"
)

func TestParseHysteria2HopPorts(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		mainPort int
		want     []int
		wantErr  bool
	}{
		{
			name:     "empty",
			raw:      "",
			mainPort: 443,
			want:     nil,
			wantErr:  false,
		},
		{
			name:     "single port",
			raw:      "20000",
			mainPort: 443,
			want:     []int{20000},
			wantErr:  false,
		},
		{
			name:     "list of ports with duplicate and mainPort",
			raw:      "20000, 20005, 443, 20005, 20010",
			mainPort: 443,
			want:     []int{20000, 20005, 20010},
			wantErr:  false,
		},
		{
			name:     "range of ports",
			raw:      "20001-20003, 20005",
			mainPort: 443,
			want:     []int{20001, 20002, 20003, 20005},
			wantErr:  false,
		},
		{
			name:     "range containing mainPort",
			raw:      "440-444",
			mainPort: 443,
			want:     []int{440, 441, 442, 444},
			wantErr:  false,
		},
		{
			name:     "invalid port",
			raw:      "abc",
			mainPort: 443,
			want:     nil,
			wantErr:  true,
		},
		{
			name:     "range inverted",
			raw:      "20010-20000",
			mainPort: 443,
			want:     nil,
			wantErr:  true,
		},
		{
			name:     "port out of bound",
			raw:      "0,70000",
			mainPort: 443,
			want:     nil,
			wantErr:  true,
		},
		{
			name:     "range too large",
			raw:      "1-60000",
			mainPort: 443,
			want:     nil,
			wantErr:  true,
		},
		{
			name:     "more than 64 ports",
			raw:      "20000-20064",
			mainPort: 443,
			want:     nil,
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseHysteria2HopPorts(tc.raw, tc.mainPort)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseHysteria2HopPorts(%q) error = %v, wantErr %v", tc.raw, err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseHysteria2HopPorts(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestHysteria2HopPacketConnRoundTrip(t *testing.T) {
	mainConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mainConn.Close()

	extraConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer extraConn.Close()

	hopConn := newHysteria2HopPacketConn(mainConn, []net.PacketConn{extraConn})
	defer hopConn.Close()

	client, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// 1. 客户端往 extraConn 发包
	reqData := []byte("ping-hop")
	if _, err := client.WriteTo(reqData, extraConn.LocalAddr()); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 1024)
	_ = hopConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, fromAddr, err := hopConn.ReadFrom(buf)
	if err != nil {
		t.Fatalf("hopConn.ReadFrom failed: %v", err)
	}
	if string(buf[:n]) != "ping-hop" {
		t.Fatalf("received %q, want %q", string(buf[:n]), "ping-hop")
	}

	// 2. 服务端通过 hopConn 回包，必须从收包的 socket（extraConn）发回
	respData := []byte("pong-hop")
	if _, err := hopConn.WriteTo(respData, fromAddr); err != nil {
		t.Fatalf("hopConn.WriteTo failed: %v", err)
	}

	clientBuf := make([]byte, 1024)
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	cn, serverAddr, err := client.ReadFrom(clientBuf)
	if err != nil {
		t.Fatalf("client.ReadFrom failed: %v", err)
	}
	if string(clientBuf[:cn]) != "pong-hop" {
		t.Fatalf("client received %q, want %q", string(clientBuf[:cn]), "pong-hop")
	}

	// 确认回包的来源地址是 extraConn 的地址（保证客户端源端口匹配）
	if serverAddr.String() != extraConn.LocalAddr().String() {
		t.Fatalf("expected response from extraConn %s, got from %s", extraConn.LocalAddr(), serverAddr)
	}
}
