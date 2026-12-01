package grpc

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/encoding/protowire"
)

// 新节点端发来面板还不认识的消息（oneof 的新分支在这里只是未知字段）：记一条日志后照常收后面的消息，流不断。
// 新功能靠能力名门控，这里兜住两端版本错开时漏过去的消息。
func TestSessionIgnoresUnknownBody(t *testing.T) {
	client, _ := startControl(t, newFakeBackend(), testSessionOpt, true)
	ctx, cancel := streamCtx(t)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(helloMsg(&nodev1.Hello{Features: []string{"users_delta"}})); err != nil {
		t.Fatal(err)
	}
	if recvResp(t, stream).GetWelcome() == nil {
		t.Fatal("期望 Welcome")
	}
	unknown := &nodev1.SessionRequest{Seq: 2}
	unknown.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 999, protowire.BytesType), "future"))
	if err := stream.Send(unknown); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&nodev1.SessionRequest{Seq: 3, Body: &nodev1.SessionRequest_Traffic{Traffic: &nodev1.TrafficReport{ReportId: "after-unknown"}}}); err != nil {
		t.Fatal(err)
	}
	if ack := recvResp(t, stream); ack.GetTrafficAck().GetReportId() != "after-unknown" {
		t.Fatalf("未知消息之后应照常回 TrafficAck，得 %v", ack)
	}
}
