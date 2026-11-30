package wire

import (
	"slices"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/aegis/internal/module/node/service"
)

// Welcome 的传输优先序：名字译成 proto 枚举、顺序不变、认不出的名字跳过；为空时不带 transport_policy（旧节点看不到新字段）。
func TestOutboundWelcomeTransportPolicy(t *testing.T) {
	msgs := outboundToProto(service.Outbound{Kind: service.OutWelcome, Welcome: service.Welcome{
		SessionID: "s", TransportOrder: []string{service.TransportWebSocket, "quic", service.TransportGRPC, service.TransportHTTPS},
	}})
	w := msgs[0].GetWelcome()
	want := []nodev1.Transport{nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_GRPC, nodev1.Transport_TRANSPORT_HTTPS}
	if w == nil || !slices.Equal(w.GetTransportPolicy().GetOrder(), want) {
		t.Fatalf("transport_policy 不符：%v", w.GetTransportPolicy())
	}
	none := outboundToProto(service.Outbound{Kind: service.OutWelcome, Welcome: service.Welcome{SessionID: "s"}})
	if none[0].GetWelcome().GetTransportPolicy() != nil {
		t.Fatal("没有优先序时不该带 transport_policy")
	}
	// 与 transportName 互为反向
	for _, tr := range []nodev1.Transport{nodev1.Transport_TRANSPORT_GRPC, nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_HTTPS} {
		if transportOf(transportName(tr)) != tr {
			t.Fatalf("%v 往返不一致", tr)
		}
	}
}
