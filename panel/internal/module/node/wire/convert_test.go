package wire

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/proto"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/service"
)

// 每个字段都取最长编码（负 UID 的 varint 10 字节、seq 取最大）时，每一块满员的全量名单都不落进 gRPC 1 MB 那一档发送缓冲
// （UsersChunkSize 的注释）。档位直接问 gRPC 的缺省缓冲池，升级 grpc-go 改了档位这里会发现。
func TestUsersFullChunkFitsSendBuffer(t *testing.T) {
	users := make([]service.RosterUser, 2*service.UsersChunkSize)
	for i := range users {
		users[i] = service.RosterUser{
			UID: math.MinInt64, UUID: uuid.New(), SpeedLimitKbps: math.MaxUint32, DeviceLimit: math.MaxUint32, ConnLimit: math.MaxUint32,
		}
	}
	r := &service.NodeRoster{NodeID: uuid.New(), Version: "u1-" + strings.Repeat("f", 64), Users: users}
	var chunks int
	for msg := range UsersFullChunks(r) {
		chunks++
		msg.Seq = math.MaxUint64
		if got := msg.GetUsersFull().GetUsers()[0].GetConnLimit(); got != math.MaxUint32 {
			t.Fatalf("名单里的连接数上限 = %d，应原样下发", got)
		}
		size := proto.Size(msg)
		buf := mem.DefaultBufferPool().Get(size)
		got := cap(*buf)
		mem.DefaultBufferPool().Put(buf)
		if got >= 1<<20 {
			t.Fatalf("第 %d 块编码后 %d 字节，占了 %d 字节的发送缓冲", chunks, size, got)
		}
	}
	if chunks != 2 {
		t.Fatalf("块数 %d，应为 2", chunks)
	}
}

// 空名单也发一块；中途不要了（发送失败）就不再转后面的块（迭代器在 yield 返回 false 后还调会 panic）。
func TestUsersFullChunksEmptyAndStop(t *testing.T) {
	var n int
	for msg := range UsersFullChunks(&service.NodeRoster{NodeID: uuid.New(), Version: "u1-empty"}) {
		if uf := msg.GetUsersFull(); uf.GetChunkTotal() != 1 || len(uf.GetUsers()) != 0 {
			t.Fatalf("空名单块：total=%d users=%d", uf.GetChunkTotal(), len(uf.GetUsers()))
		}
		n++
	}
	if n != 1 {
		t.Fatalf("空名单发了 %d 块", n)
	}
	r := &service.NodeRoster{NodeID: uuid.New(), Version: "u1-big", Users: make([]service.RosterUser, 3*service.UsersChunkSize)}
	n = 0
	for range UsersFullChunks(r) {
		n++
		break
	}
	if n != 1 {
		t.Fatalf("break 后还在出块：%d", n)
	}
}

func TestUpgradeReportFromProto(t *testing.T) {
	job := uuid.MustParse("0190a000-0000-7000-8000-000000000099")
	cases := []struct {
		name string
		in   *nodev1.UpgradeReport
		ok   bool
		want fleetsvc.UpgradeReport
	}{
		{
			name: "staged",
			in: &nodev1.UpgradeReport{
				JobId: job.String(), Phase: nodev1.UpgradePhase_UPGRADE_PHASE_STAGED,
				ReasonCode: "rc", Detail: "det",
			},
			ok:   true,
			want: fleetsvc.UpgradeReport{JobID: job, Phase: fleetsvc.UpgradePhaseStaged, ReasonCode: "rc", Detail: "det"},
		},
		{
			name: "failed",
			in:   &nodev1.UpgradeReport{JobId: job.String(), Phase: nodev1.UpgradePhase_UPGRADE_PHASE_FAILED},
			ok:   true,
			want: fleetsvc.UpgradeReport{JobID: job, Phase: fleetsvc.UpgradePhaseFailed},
		},
		{
			name: "rolled_back",
			in:   &nodev1.UpgradeReport{JobId: job.String(), Phase: nodev1.UpgradePhase_UPGRADE_PHASE_ROLLED_BACK},
			ok:   true,
			want: fleetsvc.UpgradeReport{JobID: job, Phase: fleetsvc.UpgradePhaseRolledBack},
		},
		{name: "empty job", in: &nodev1.UpgradeReport{Phase: nodev1.UpgradePhase_UPGRADE_PHASE_STAGED}, ok: false},
		{name: "bad job", in: &nodev1.UpgradeReport{JobId: "not-a-uuid", Phase: nodev1.UpgradePhase_UPGRADE_PHASE_STAGED}, ok: false},
		{name: "unspecified", in: &nodev1.UpgradeReport{JobId: job.String(), Phase: nodev1.UpgradePhase_UPGRADE_PHASE_UNSPECIFIED}, ok: false},
		{name: "unknown phase", in: &nodev1.UpgradeReport{JobId: job.String(), Phase: nodev1.UpgradePhase(99)}, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := UpgradeReportFromProto(tc.in)
			if ok != tc.ok {
				t.Fatalf("ok=%v 期望 %v", ok, tc.ok)
			}
			if !tc.ok {
				return
			}
			if got.JobID != tc.want.JobID || got.Phase != tc.want.Phase || got.ReasonCode != tc.want.ReasonCode || got.Detail != tc.want.Detail {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestHeartbeatFromProtoCert(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	notAfter := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	next := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	hb := HeartbeatFromProto(&nodev1.Heartbeat{
		Nodes: []*nodev1.NodeRuntime{{
			NodeId: id.String(),
			Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING,
			Cert: &nodev1.CertStatus{
				Identifier:      "node.example.com",
				NotAfterUnix:    notAfter.Unix(),
				ErrorCode:       "challenge_failed",
				ErrorDetail:     "detail",
				NextAttemptUnix: next.Unix(),
			},
		}},
	})
	if len(hb.Nodes) != 1 {
		t.Fatalf("nodes=%d", len(hb.Nodes))
	}
	rt := hb.Nodes[0]
	if rt.Cert == nil {
		t.Fatal("Cert 应为非 nil")
	}
	if rt.Cert.Identifier != "node.example.com" || rt.Cert.ErrorCode != "challenge_failed" || rt.Cert.ErrorDetail != "detail" {
		t.Fatalf("Cert 字符串: %+v", rt.Cert)
	}
	if rt.Cert.NotAfter == nil || !rt.Cert.NotAfter.Equal(notAfter) {
		t.Fatalf("NotAfter=%v want %v", rt.Cert.NotAfter, notAfter)
	}
	if rt.Cert.NextAttempt == nil || !rt.Cert.NextAttempt.Equal(next) {
		t.Fatalf("NextAttempt=%v want %v", rt.Cert.NextAttempt, next)
	}

	hb0 := HeartbeatFromProto(&nodev1.Heartbeat{
		Nodes: []*nodev1.NodeRuntime{{
			NodeId: id.String(),
			Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING,
			Cert:   &nodev1.CertStatus{NotAfterUnix: 0, NextAttemptUnix: 0},
		}},
	})
	if hb0.Nodes[0].Cert == nil {
		t.Fatal("Cert 应为非 nil")
	}
	if hb0.Nodes[0].Cert.NotAfter != nil || hb0.Nodes[0].Cert.NextAttempt != nil {
		t.Fatalf("0 应转 nil: NotAfter=%v NextAttempt=%v", hb0.Nodes[0].Cert.NotAfter, hb0.Nodes[0].Cert.NextAttempt)
	}
}

// 节点端自报的时间戳越界（毫秒误写成秒、int64 极值、负数）当没报，整拍运行状态仍能序列化（certs 审查 S6）。
func TestHeartbeatFromProtoCertClampsTimestamps(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	for _, u := range []int64{math.MaxInt64, math.MinInt64, -1, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli(), time.Date(1999, 12, 31, 0, 0, 0, 0, time.UTC).Unix()} {
		hb := HeartbeatFromProto(&nodev1.Heartbeat{
			Nodes: []*nodev1.NodeRuntime{{
				NodeId: id.String(),
				Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING,
				Cert:   &nodev1.CertStatus{Identifier: "node.example.com", NotAfterUnix: u, NextAttemptUnix: u},
			}},
		})
		c := hb.Nodes[0].Cert
		if c == nil || c.NotAfter != nil || c.NextAttempt != nil {
			t.Fatalf("u=%d 应转 nil: %+v", u, c)
		}
		if _, err := json.Marshal(hb.Nodes); err != nil {
			t.Fatalf("u=%d 序列化失败: %v", u, err)
		}
	}
}

func TestHeartbeatFromProtoRealityTarget(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	checked := time.Date(2026, 11, 10, 4, 0, 0, 0, time.UTC)
	hb := HeartbeatFromProto(&nodev1.Heartbeat{Nodes: []*nodev1.NodeRuntime{{
		NodeId: id.String(), Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING,
		RealityTarget: &nodev1.RealityTargetStatus{
			CheckedAtUnix: checked.Unix(), Tls13: true, HybridOnlyOk: true, SelectedGroup: 4588, H2: true, HandshakeMs: 120,
		},
	}}})
	r := hb.Nodes[0].RealityTarget
	if r == nil || !r.CheckedAt.Equal(checked) || !r.TLS13 || !r.HybridOK || r.Group != 4588 || !r.H2 || r.HandshakeMS != 120 || r.ErrorCode != "" {
		t.Fatalf("自测结果没转对: %+v", r)
	}
	// 检测时间不合理的整条当没带
	for _, u := range []int64{0, -1, math.MaxInt64, checked.UnixMilli()} {
		hb := HeartbeatFromProto(&nodev1.Heartbeat{Nodes: []*nodev1.NodeRuntime{{
			NodeId: id.String(), Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING,
			RealityTarget: &nodev1.RealityTargetStatus{CheckedAtUnix: u, ErrorCode: "timeout"},
		}}})
		if hb.Nodes[0].RealityTarget != nil {
			t.Fatalf("u=%d 应当没带: %+v", u, hb.Nodes[0].RealityTarget)
		}
	}
}

func TestHelloFromProtoConfiguredTransports(t *testing.T) {
	h := HelloFromProto(&nodev1.Hello{ConfiguredTransports: []nodev1.Transport{
		nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_GRPC,
		nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_UNSPECIFIED,
	}})
	if !slices.Equal(h.ConfiguredTransports, []string{service.TransportWebSocket, service.TransportGRPC}) {
		t.Fatalf("ConfiguredTransports = %v", h.ConfiguredTransports)
	}
}

func TestHelloFromProtoUpgradeFields(t *testing.T) {
	job := uuid.MustParse("0190a000-0000-7000-8000-000000000088")
	h := HelloFromProto(&nodev1.Hello{
		BuildSerial: 1792540800,
		LastUpgrade: &nodev1.UpgradeReport{
			JobId: job.String(), Phase: nodev1.UpgradePhase_UPGRADE_PHASE_ROLLED_BACK, ReasonCode: "confirm_timeout",
		},
	})
	if h.BuildSerial != 1792540800 {
		t.Fatalf("BuildSerial=%d", h.BuildSerial)
	}
	if h.LastUpgrade == nil {
		t.Fatal("LastUpgrade 应为非 nil")
	}
	if h.LastUpgrade.JobID != job || h.LastUpgrade.Phase != fleetsvc.UpgradePhaseRolledBack || h.LastUpgrade.ReasonCode != "confirm_timeout" {
		t.Fatalf("LastUpgrade=%+v", h.LastUpgrade)
	}

	if h.Process != nil {
		t.Fatalf("旧节点不带进程健康：%+v", h.Process)
	}
	hp := HelloFromProto(&nodev1.Hello{Process: &nodev1.ProcessHealth{StartedUnix: 5, UncleanExits_24H: 2, LastExitUnix: 4, LastExitReason: "killed"}})
	if hp.Process == nil || *hp.Process != (service.ProcessHealth{StartedUnix: 5, UncleanExits24h: 2, LastExitUnix: 4, LastExitReason: "killed"}) {
		t.Fatalf("Process=%+v", hp.Process)
	}

	h2 := HelloFromProto(&nodev1.Hello{
		BuildSerial: 1,
		LastUpgrade: &nodev1.UpgradeReport{JobId: "bad", Phase: nodev1.UpgradePhase_UPGRADE_PHASE_STAGED},
	})
	if h2.LastUpgrade != nil {
		t.Fatalf("非法 LastUpgrade 应为 nil，得到 %+v", h2.LastUpgrade)
	}

	h3 := HelloFromProto(&nodev1.Hello{BuildSerial: 2})
	if h3.LastUpgrade != nil {
		t.Fatal("无 LastUpgrade 应为 nil")
	}
}

func TestOutboundUpgradeToProto(t *testing.T) {
	job := uuid.MustParse("0190a000-0000-7000-8000-000000000077")
	manifest := []byte("{}")
	sig := []byte("sig")
	msgs := outboundToProto(service.Outbound{
		Kind: service.OutUpgrade,
		Upgrade: fleetsvc.UpgradeCommand{
			JobID: job, Manifest: manifest, Signature: sig,
			BinaryURL: "https://panel.example.com/pdnd/bin/pandora-native-linux-amd64", ConfirmWithinSec: 180,
		},
	})
	if len(msgs) != 1 {
		t.Fatalf("消息数 %d", len(msgs))
	}
	u := msgs[0].GetCommand().GetUpgrade()
	if u == nil {
		t.Fatal("期望 Upgrade command")
	}
	if u.GetJobId() != job.String() {
		t.Fatalf("job_id=%q", u.GetJobId())
	}
	if !bytes.Equal(u.GetManifest(), manifest) || !bytes.Equal(u.GetSignature(), sig) {
		t.Fatalf("manifest/sig 不符")
	}
	if u.GetBinaryUrl() != "https://panel.example.com/pdnd/bin/pandora-native-linux-amd64" || u.GetConfirmWithinSec() != 180 {
		t.Fatalf("url/sec 不符 url=%q sec=%d", u.GetBinaryUrl(), u.GetConfirmWithinSec())
	}
}

// 流量条目的成员（组、编号）原样带进会话层（丢了就按入口倍率计费，成员倍率失效）；老节点不填即 0；
// 编号 0 时组不算数，组解析不了按零值（查不到成员，按 1）。
func TestTrafficFromProtoKeepsChainMember(t *testing.T) {
	id, g := uuid.New(), uuid.New()
	r, ok := TrafficFromProto(&nodev1.TrafficReport{ReportId: "r-1", Entries: []*nodev1.TrafficEntry{
		{NodeId: id.String(), Uid: 7, ChainCode: 3, ChainGroup: g.String(), Upload: 1, Download: 2},
		{NodeId: id.String(), Uid: 7, ChainGroup: g.String(), Upload: 5},
		{NodeId: id.String(), Uid: 7, ChainCode: 4, ChainGroup: "坏", Upload: 6},
	}})
	if !ok || len(r.Entries) != 3 || r.Entries[0].ChainCode != 3 || r.Entries[0].ChainGroup != g || r.Entries[0].Download != 2 ||
		r.Entries[1].ChainCode != 0 || r.Entries[1].ChainGroup != uuid.Nil || r.Entries[2].ChainCode != 4 || r.Entries[2].ChainGroup != uuid.Nil {
		t.Fatalf("转换结果 %+v %v", r, ok)
	}
}

// 规则集：配置带的规则集每份一条 RuleSets 排在配置之前（合成一条会超单帧上限）；补发的规则集同样每份一条；
// Hello 报的本机规则集摘要统一成小写。
func TestRuleSetsToProto(t *testing.T) {
	a := service.RuleSetData{SHA256: strings.Repeat("a", 64), Content: []byte(`{"domain":["a.example"]}`)}
	b := service.RuleSetData{SHA256: strings.Repeat("b", 64), Content: []byte(`{"ip_cidr":["198.51.100.0/24"]}`)}
	msgs := outboundToProto(service.Outbound{Kind: service.OutConfig, Config: service.ServerConfigOut{ReleaseID: "r1", RuleSets: []service.RuleSetData{a, b}}})
	if len(msgs) != 3 || msgs[2].GetConfig().GetReleaseId() != "r1" {
		t.Fatalf("应是两条规则集加一份配置：%v", msgs)
	}
	for i, want := range []service.RuleSetData{a, b} {
		sets := msgs[i].GetRuleSets().GetSets()
		if len(sets) != 1 || sets[0].GetSha256() != want.SHA256 || !bytes.Equal(sets[0].GetContent(), want.Content) {
			t.Fatalf("第 %d 条：%v", i, sets)
		}
	}
	if msgs := outboundToProto(service.Outbound{Kind: service.OutConfig}); len(msgs) != 1 || msgs[0].GetConfig() == nil {
		t.Fatalf("没有规则集时只有配置：%v", msgs)
	}
	if msgs := outboundToProto(service.Outbound{Kind: service.OutRuleSets, RuleSets: []service.RuleSetData{b}}); len(msgs) != 1 || msgs[0].GetRuleSets().GetSets()[0].GetSha256() != b.SHA256 {
		t.Fatalf("补发：%v", msgs)
	}
	h := HelloFromProto(&nodev1.Hello{RuleSetSha256: []string{strings.Repeat("A", 64)}})
	if len(h.RuleSetSHA256) != 1 || h.RuleSetSHA256[0] != strings.Repeat("a", 64) {
		t.Fatalf("Hello 规则集摘要：%v", h.RuleSetSHA256)
	}
}

// 心跳里的出站组健康按原顺序转成服务层的类型；没带的节点为空。
func TestHeartbeatFromProtoOutboundGroups(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	hb := HeartbeatFromProto(&nodev1.Heartbeat{Nodes: []*nodev1.NodeRuntime{
		{NodeId: a.String(), Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING, OutboundGroups: []*nodev1.OutboundGroupMember{{Group: "g", Member: "m2", Up: false}, {Group: "g", Member: "m1", Up: true}}},
		{NodeId: b.String(), Status: nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING},
	}})
	if len(hb.Nodes) != 2 {
		t.Fatalf("节点数 %d", len(hb.Nodes))
	}
	want := []service.OutboundGroupMember{{Group: "g", Member: "m2"}, {Group: "g", Member: "m1", Up: true}}
	if !slices.Equal(hb.Nodes[0].OutboundGroups, want) || hb.Nodes[1].OutboundGroups != nil {
		t.Fatalf("组健康 = %+v / %+v", hb.Nodes[0].OutboundGroups, hb.Nodes[1].OutboundGroups)
	}
}
