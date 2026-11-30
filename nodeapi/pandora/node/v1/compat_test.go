package nodev1

import (
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// legacyFile 返回把 defense_v1 之后新增的字段与消息都删掉的 node.proto 描述，代表还没升级的对端。
func legacyFile(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(File_pandora_node_v1_node_proto)
	newMessages := map[string]bool{"DefenseReport": true, "DefenseBucket": true, "DefenseStats": true, "DefenseRules": true}
	var msgs []*descriptorpb.DescriptorProto
	for _, m := range fdp.MessageType {
		if newMessages[m.GetName()] {
			continue
		}
		switch m.GetName() {
		case "SessionRequest", "SessionResponse":
			var fields []*descriptorpb.FieldDescriptorProto
			for _, f := range m.Field {
				if f.GetTypeName() == ".pandora.node.v1.DefenseReport" || f.GetTypeName() == ".pandora.node.v1.DefenseRules" {
					continue
				}
				fields = append(fields, f)
			}
			m.Field = fields
		}
		msgs = append(msgs, m)
	}
	fdp.MessageType = msgs
	var enums []*descriptorpb.EnumDescriptorProto
	for _, e := range fdp.EnumType {
		if e.GetName() != "DefenseScenario" {
			enums = append(enums, e)
		}
	}
	fdp.EnumType = enums
	fd, err := protodesc.NewFile(fdp, nil)
	if err != nil {
		t.Fatalf("构造旧版描述失败：%v", err)
	}
	return fd
}

// 新节点 + 旧面板：旧面板收到 defense_report 时不报错，body 是空的（recvLoop 走「无法识别，忽略」），
// seq 与其它字段照常解出，未知字段原样保留。
func TestDefenseReportIsIgnoredByLegacyPanel(t *testing.T) {
	legacy := legacyFile(t)
	req := &SessionRequest{Seq: 7, Body: &SessionRequest_DefenseReport{DefenseReport: &DefenseReport{
		BootId: "boot-1", BatchSeq: 3,
		Buckets: []*DefenseBucket{{Source: "203.0.113.9", Scenario: DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL, Count: 5}},
	}}}
	wire, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	old := dynamicpb.NewMessage(legacy.Messages().ByName("SessionRequest"))
	if err := proto.Unmarshal(wire, old); err != nil {
		t.Fatalf("旧面板解析新节点的消息失败：%v", err)
	}
	if got := old.Get(old.Descriptor().Fields().ByName("seq")).Uint(); got != 7 {
		t.Fatalf("seq 应保留，实际 %d", got)
	}
	if which := old.WhichOneof(old.Descriptor().Oneofs().ByName("body")); which != nil {
		t.Fatalf("旧面板不该认出 defense_report，却解成了 %s", which.Name())
	}
	if len(old.GetUnknown()) == 0 {
		t.Fatal("未知字段应原样保留")
	}
}

// 旧节点 + 新面板：旧节点发的消息新面板照常解析；新面板下发的 defense_rules 旧节点忽略。
func TestLegacyNodeTalksToNewPanel(t *testing.T) {
	legacy := legacyFile(t)
	hello := &SessionRequest{Seq: 1, Body: &SessionRequest_Hello{Hello: &Hello{AgentVersion: "old", Features: []string{"users_delta"}}}}
	wire, err := proto.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	// 旧节点序列化同一条消息：字节应能被新面板的生成代码解出，且没有 defense_v1。
	oldMsg := dynamicpb.NewMessage(legacy.Messages().ByName("SessionRequest"))
	if err := proto.Unmarshal(wire, oldMsg); err != nil {
		t.Fatal(err)
	}
	oldWire, err := proto.Marshal(oldMsg)
	if err != nil {
		t.Fatal(err)
	}
	var got SessionRequest
	if err := proto.Unmarshal(oldWire, &got); err != nil {
		t.Fatalf("新面板解析旧节点消息失败：%v", err)
	}
	if got.GetHello().GetAgentVersion() != "old" || got.GetSeq() != 1 {
		t.Fatalf("旧节点 Hello 解析不对：%+v", &got)
	}
	for _, f := range got.GetHello().GetFeatures() {
		if f == "defense_v1" {
			t.Fatal("旧节点不该声明 defense_v1")
		}
	}

	resp := &SessionResponse{Seq: 2, Body: &SessionResponse_DefenseRules{DefenseRules: &DefenseRules{Bundle: []byte("x"), KeyId: "k"}}}
	rw, err := proto.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	oldResp := dynamicpb.NewMessage(legacy.Messages().ByName("SessionResponse"))
	if err := proto.Unmarshal(rw, oldResp); err != nil {
		t.Fatalf("旧节点解析 defense_rules 失败：%v", err)
	}
	if oldResp.WhichOneof(oldResp.Descriptor().Oneofs().ByName("body")) != nil {
		t.Fatal("旧节点不该认出 defense_rules")
	}
}

// 场景编号写进线格式，只增不改：这张表任何一行变了都是破坏性改动。
func TestDefenseScenarioNumbersAreFrozen(t *testing.T) {
	want := map[DefenseScenario]int32{
		DefenseScenario_DEFENSE_SCENARIO_UNSPECIFIED:         0,
		DefenseScenario_DEFENSE_SCENARIO_REALITY_REJECT:      1,
		DefenseScenario_DEFENSE_SCENARIO_TLS_GARBAGE:         2,
		DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_RESET:     3,
		DefenseScenario_DEFENSE_SCENARIO_SLOW_HANDSHAKE:      4,
		DefenseScenario_DEFENSE_SCENARIO_PROTOCOL_GARBAGE:    5,
		DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL:           6,
		DefenseScenario_DEFENSE_SCENARIO_REPLAY_HIT:          7,
		DefenseScenario_DEFENSE_SCENARIO_FALLBACK_ABUSE:      8,
		DefenseScenario_DEFENSE_SCENARIO_MULTI_PORT:          9,
		DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_THROTTLED: 10,
	}
	for k, v := range want {
		if int32(k) != v {
			t.Errorf("%s 的编号变了：%d != %d", k, int32(k), v)
		}
	}
}
