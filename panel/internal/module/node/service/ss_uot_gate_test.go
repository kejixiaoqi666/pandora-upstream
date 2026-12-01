package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// 服务器不支持 ss_uot_v1 时去掉 Shadowsocks 节点的 client_udp_over_tcp（节点照常出）；支持时、别的协议、没开的都不动。
func TestGateSSUoT(t *testing.T) {
	okServer, oldServer := uuid.New(), uuid.New()
	rows := []repo.DeliveryNodeRow{
		{ID: uuid.New(), ServerID: oldServer, NodeType: "shadowsocks", ProtocolConfig: `{"cipher":"aes-128-gcm","client_udp_over_tcp":true}`},
		{ID: uuid.New(), ServerID: okServer, NodeType: "shadowsocks", ProtocolConfig: `{"cipher":"aes-128-gcm","client_udp_over_tcp":true}`},
		{ID: uuid.New(), ServerID: oldServer, NodeType: "trojan", ProtocolConfig: `{"client_udp_over_tcp":true}`},
		{ID: uuid.New(), ServerID: oldServer, NodeType: "shadowsocks", ProtocolConfig: `{"cipher":"aes-128-gcm"}`},
	}
	if err := gateSSUoT(rows, func(id uuid.UUID) bool { return id == okServer }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rows[0].ProtocolConfig, "client_udp_over_tcp") || !strings.Contains(rows[0].ProtocolConfig, "aes-128-gcm") {
		t.Fatalf("不支持的服务器应只去掉这一项: %s", rows[0].ProtocolConfig)
	}
	if !strings.Contains(rows[1].ProtocolConfig, "client_udp_over_tcp") {
		t.Fatalf("支持的服务器不该动: %s", rows[1].ProtocolConfig)
	}
	if rows[2].ProtocolConfig != `{"client_udp_over_tcp":true}` || rows[3].ProtocolConfig != `{"cipher":"aes-128-gcm"}` {
		t.Fatalf("别的协议、没开的不该动: %s / %s", rows[2].ProtocolConfig, rows[3].ProtocolConfig)
	}

	bad := []repo.DeliveryNodeRow{{ID: uuid.New(), ServerID: oldServer, NodeType: "shadowsocks", ProtocolConfig: `client_udp_over_tcp`}}
	if err := gateSSUoT(bad, func(uuid.UUID) bool { return false }); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}
