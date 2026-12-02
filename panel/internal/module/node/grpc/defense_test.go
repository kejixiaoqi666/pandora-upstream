package grpc

import (
	"context"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// defenseBackend 在假后端上加 IngestDefense（service.DefenseBackend）。
type defenseBackend struct {
	*fakeBackend
	dmu     sync.Mutex
	reports []securitysvc.DefenseReport
}

func (d *defenseBackend) IngestDefense(_ context.Context, _ uuid.UUID, r securitysvc.DefenseReport) error {
	d.dmu.Lock()
	d.reports = append(d.reports, r)
	d.dmu.Unlock()
	return nil
}

func (d *defenseBackend) got() []securitysvc.DefenseReport {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	return append([]securitysvc.DefenseReport(nil), d.reports...)
}

// 节点在流上发的防御上报经 recvLoop 转成 service 类型并交给后端；Welcome 里声明了 defense_v1。
func TestSessionDefenseReportReachesBackend(t *testing.T) {
	b := &defenseBackend{fakeBackend: newFakeBackend()}
	client, _ := startControl(t, b, testSessionOpt, true)
	ctx, cancel := streamCtx(t)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(helloMsg(&nodev1.Hello{Features: []string{"users_delta", "defense_v1", "unknown_feature"}})); err != nil {
		t.Fatal(err)
	}
	welcome := recvResp(t, stream)
	if welcome.GetWelcome() == nil {
		t.Fatalf("期望 Welcome，得到 %v", welcome)
	}
	var hasDefense bool
	for _, f := range welcome.GetWelcome().GetFeatures() {
		hasDefense = hasDefense || f == "defense_v1"
		if f == "unknown_feature" {
			t.Fatal("面板不该回声它不认识的能力")
		}
	}
	if !hasDefense {
		t.Fatalf("Welcome 应声明 defense_v1：%v", welcome.GetWelcome().GetFeatures())
	}

	now := time.Now()
	if err := stream.Send(&nodev1.SessionRequest{Seq: 2, Body: &nodev1.SessionRequest_DefenseReport{DefenseReport: &nodev1.DefenseReport{
		BootId: "boot-x", BatchSeq: 9,
		WindowStartUnixMs: now.Add(-time.Minute).UnixMilli(), WindowEndUnixMs: now.UnixMilli(),
		DroppedBuckets: 3,
		Stats:          &nodev1.DefenseStats{Mode: "monitor", Tarpitted: 4, TrackedSources: 2, Tripped: true},
		Buckets: []*nodev1.DefenseBucket{
			{Source: "203.0.113.5", Scenario: nodev1.DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL, Count: 7, FirstUnixMs: now.Add(-50 * time.Second).UnixMilli(),
				LastUnixMs: now.UnixMilli(), Inbound: "n1", Level: 2, Authenticated: true, ObserveOnly: false,
				PortPairs: 6, PortSame: 4, PortSeq: 1, Detail: 3, DistinctCredentials: 5, Infrastructure: true},
			{Source: "not-an-ip", Scenario: nodev1.DefenseScenario_DEFENSE_SCENARIO_TLS_GARBAGE, Count: 1},
			{Source: " 2001:db8::1 ", Scenario: nodev1.DefenseScenario_DEFENSE_SCENARIO_REPLAY_HIT, Count: 2, ObserveOnly: true},
		},
	}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return len(b.got()) == 1 }, "后端收到防御上报")
	r := b.got()[0]
	if r.BootID != "boot-x" || r.BatchSeq != 9 || r.DroppedBuckets != 3 || r.Stats.Mode != "monitor" || r.Stats.Tarpitted != 4 ||
		r.Stats.TrackedSources != 2 || !r.Stats.Tripped {
		t.Fatalf("头部或统计转换不对：%+v", r)
	}
	if len(r.Buckets) != 2 {
		t.Fatalf("无效来源的桶应在传输层丢掉，得到 %d 个桶", len(r.Buckets))
	}
	if x := r.Buckets[0]; x.Source.String() != "203.0.113.5" || x.Scenario != 6 || x.Count != 7 || x.Inbound != "n1" || x.Level != 2 || !x.Authenticated || x.ObserveOnly {
		t.Fatalf("桶转换不对：%+v", x)
	} else if x.PortPairs != 6 || x.PortSame != 4 || x.PortSeq != 1 {
		t.Fatalf("端口摘要转换不对：%+v", x)
	} else if x.Detail != 3 || x.DistinctCredentials != 5 || !x.Infrastructure {
		t.Fatalf("子原因、凭据数或基础设施标记转换不对：%+v", x)
	}
	if x := r.Buckets[1]; x.Source.String() != "2001:db8::1" || x.Scenario != 7 || !x.ObserveOnly {
		t.Fatalf("带空格的 IPv6 来源应被裁剪后解析：%+v", x)
	}
}

// 后端没实现 DefenseBackend（旧替身 / 精简装配）：收到防御上报只是忽略，流不断，后续消息照常处理。
func TestSessionDefenseReportIgnoredWithoutBackendSupport(t *testing.T) {
	b := newFakeBackend()
	client, _ := startControl(t, b, testSessionOpt, true)
	ctx, cancel := streamCtx(t)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(helloMsg(&nodev1.Hello{})); err != nil {
		t.Fatal(err)
	}
	drainWelcome(t, stream)
	if err := stream.Send(&nodev1.SessionRequest{Seq: 2, Body: &nodev1.SessionRequest_DefenseReport{DefenseReport: &nodev1.DefenseReport{BootId: "b", BatchSeq: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&nodev1.SessionRequest{Seq: 3, Body: &nodev1.SessionRequest_Traffic{Traffic: &nodev1.TrafficReport{ReportId: "after-defense"}}}); err != nil {
		t.Fatal(err)
	}
	ack := recvResp(t, stream)
	if ack.GetTrafficAck().GetReportId() != "after-defense" {
		t.Fatalf("防御上报被忽略后，后面的流量上报应照常确认：%v", ack)
	}
}
