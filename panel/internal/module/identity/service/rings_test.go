package service

import (
	"testing"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func TestDeviceKey(t *testing.T) {
	k, err := deviceKey(DeviceReport{Platform: " MacIntel ", Screen: "1512x982@2", Cores: 10, Timezone: "Asia/Hong_Kong"})
	if err != nil || k != "MacIntel|1512x982@2|10|Asia/Hong_Kong" {
		t.Fatalf("%q %v", k, err)
	}
	for _, bad := range []DeviceReport{
		{Platform: "<script>"},
		{Screen: "1920*1080"},
		{Cores: -1},
		{Timezone: "Asia/上海"},
		{},
	} {
		if _, err := deviceKey(bad); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("%+v 应 422: %v", bad, err)
		}
	}
}

func TestRingsPure(t *testing.T) {
	now := time.Now()
	a, b, c, d, e := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	regs := []auditsvc.Registration{
		{UserID: a, IP: "198.51.100.1", At: now, SameIP: 2},
		{UserID: b, IP: "198.51.100.1", At: now.Add(-time.Hour), SameIP: 2},
		// 共用出口上的注册不连线
		{UserID: d, IP: "198.51.100.9", At: now, SameIP: auditsvc.SharedEgressRegistrations},
		{UserID: e, IP: "198.51.100.9", At: now, SameIP: auditsvc.SharedEgressRegistrations},
	}
	probes := []ringProbe{
		{UserID: b, Device: "iPhone|390x844@3|6|Asia/Shanghai", IPKey: "h2", IP: "198.51.100.2", LastAt: now},
		{UserID: c, Device: "iPhone|390x844@3|6|Asia/Shanghai", IPKey: "h2", IP: "198.51.100.2", LastAt: now.Add(time.Minute)},
		// 同设备、不同 IP：不连
		{UserID: d, Device: "iPhone|390x844@3|6|Asia/Shanghai", IPKey: "h3", IP: "198.51.100.3", LastAt: now},
		// 同 IP、不同设备：不连
		{UserID: e, Device: "Win32|1920x1080|8|Asia/Shanghai", IPKey: "h2", IP: "198.51.100.2", LastAt: now},
	}
	groups, shared := ringGroups(regs, probes)
	if shared != 1 || len(groups) != 2 {
		t.Fatalf("shared=%d groups=%+v", shared, groups)
	}
	rings := ringsOf(groups)
	if len(rings) != 1 || rings[0].Size != 3 || len(rings[0].Links) != 2 {
		t.Fatalf("rings %+v", rings)
	}
	if !rings[0].LastSeen.Equal(now.Add(time.Minute)) {
		t.Fatalf("last %v", rings[0].LastSeen)
	}

	// 设备这一路的共用出口：同一 IP 上出现 SharedEgressRegistrations 个账号就不连
	var many []ringProbe
	for i := 0; i < auditsvc.SharedEgressRegistrations; i++ {
		many = append(many, ringProbe{UserID: uuid.New(), Device: "x", IPKey: "hx", IP: "198.51.100.5", LastAt: now})
	}
	g2, s2 := ringGroups(nil, many)
	if len(g2) != 0 || s2 != 1 {
		t.Fatalf("共用出口没跳过 groups=%d shared=%d", len(g2), s2)
	}
}
