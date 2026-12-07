package wire

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

// FuzzProtoDecodeAndConvert 对节点控制流 protobuf 解码及各消息转换函数做模糊测试。
func FuzzProtoDecodeAndConvert(f *testing.F) {
	helloBytes, _ := proto.Marshal(&nodev1.SessionRequest{
		Seq: 1,
		Body: &nodev1.SessionRequest_Hello{Hello: &nodev1.Hello{
			AgentVersion: "1.0.0",
			BinarySha256: "ABCD",
			Host:         &nodev1.HostInfo{Hostname: "n1", CpuCores: 4},
			AppliedConfigs: []*nodev1.AppliedConfig{
				{NodeId: "11111111-1111-4111-8111-111111111111", ContentSha256: "DEF0"},
			},
		}},
	})
	hbBytes, _ := proto.Marshal(&nodev1.SessionRequest{
		Seq: 2,
		Body: &nodev1.SessionRequest_Heartbeat{Heartbeat: &nodev1.Heartbeat{
			Metrics: &nodev1.HostMetrics{CpuBp: 500},
			Nodes: []*nodev1.NodeRuntime{
				{NodeId: "11111111-1111-4111-8111-111111111111", Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING},
			},
		}},
	})
	trBytes, _ := proto.Marshal(&nodev1.SessionRequest{
		Seq: 3,
		Body: &nodev1.SessionRequest_Traffic{Traffic: &nodev1.TrafficReport{
			ReportId: "rep-1",
			Entries: []*nodev1.TrafficEntry{
				{NodeId: "11111111-1111-4111-8111-111111111111", Uid: 1, Upload: 100, Download: 200, ChainCode: 1, ChainGroup: "bad"},
			},
		}},
	})

	f.Add(helloBytes)
	f.Add(hbBytes)
	f.Add(trBytes)
	f.Add([]byte{0xff, 0xff, 0x00, 0x01})

	f.Fuzz(func(t *testing.T, data []byte) {
		var sr nodev1.SessionRequest
		if proto.Unmarshal(data, &sr) == nil {
			switch body := sr.GetBody().(type) {
			case *nodev1.SessionRequest_Hello:
				_ = HelloFromProto(body.Hello)
			case *nodev1.SessionRequest_Heartbeat:
				_ = HeartbeatFromProto(body.Heartbeat)
			case *nodev1.SessionRequest_Traffic:
				_, _ = TrafficFromProto(body.Traffic)
			case *nodev1.SessionRequest_Online:
				_ = OnlineFromProto(body.Online)
			case *nodev1.SessionRequest_AccessReport:
				_ = AccessFromProto(body.AccessReport)
			case *nodev1.SessionRequest_AuditReport:
				_ = AuditFromProto(body.AuditReport)
			case *nodev1.SessionRequest_DefenseReport:
				_ = DefenseFromProto(body.DefenseReport)
			case *nodev1.SessionRequest_ConfigAck:
				_, _ = ConfigAckFromProto(body.ConfigAck)
			case *nodev1.SessionRequest_UsersAck:
				_, _ = UsersAckFromProto(body.UsersAck)
			case *nodev1.SessionRequest_UpgradeReport:
				_, _ = UpgradeReportFromProto(body.UpgradeReport)
			}
		}

		var tr nodev1.TrafficReport
		if proto.Unmarshal(data, &tr) == nil {
			_, _ = TrafficFromProto(&tr)
		}
		var df nodev1.DefenseReport
		if proto.Unmarshal(data, &df) == nil {
			_ = DefenseFromProto(&df)
		}
	})
}
