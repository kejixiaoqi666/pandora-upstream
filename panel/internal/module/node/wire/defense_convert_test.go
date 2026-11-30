package wire

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/aegis/internal/module/node/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// 开关下发的转换：修订号、总开关和 L2–L5 原样带到线上；负修订号夹成 0。
func TestOutboundDefenseSettingsToProto(t *testing.T) {
	msgs := outboundToProto(service.Outbound{Kind: service.OutDefenseSettings, Defense: securitysvc.DefenseSettings{
		Revision: 9, Mode: "monitor", Level2: "off", Level3: "enforce", Level4: "monitor", Level5: "monitor",
	}})
	if len(msgs) != 1 {
		t.Fatalf("消息数 %d", len(msgs))
	}
	d := msgs[0].GetDefenseSettings()
	if d == nil || d.GetRevision() != 9 || d.GetMode() != "monitor" || d.GetLevel2() != "off" ||
		d.GetLevel3() != "enforce" || d.GetLevel4() != "monitor" || d.GetLevel5() != "monitor" {
		t.Fatalf("开关转换不符：%+v", d)
	}
	neg := outboundToProto(service.Outbound{Kind: service.OutDefenseSettings, Defense: securitysvc.DefenseSettings{Revision: -1}})
	if neg[0].GetDefenseSettings().GetRevision() != 0 {
		t.Fatal("负修订号应夹成 0")
	}
}

// 节点上报的生效模式与已应用修订号带到 service。
func TestDefenseStatsCarriesAppliedSettings(t *testing.T) {
	got := DefenseFromProto(&nodev1.DefenseReport{Stats: &nodev1.DefenseStats{
		Mode: "enforce", EffectiveLevels: "L2:enforce,L3:monitor", AppliedSettingsRevision: 4,
	}})
	if got.Stats.EffectiveLevels != "L2:enforce,L3:monitor" || got.Stats.AppliedSettingsRevision != 4 {
		t.Fatalf("%+v", got.Stats)
	}
}

// 内核层状态码与端口扫描标记数带到 service；旧节点不报时是空串。
func TestDefenseStatsCarriesKernelFW(t *testing.T) {
	got := DefenseFromProto(&nodev1.DefenseReport{Stats: &nodev1.DefenseStats{KernelFw: "helper_error", KernelFwScanFlags: 9}})
	if got.Stats.KernelFW != "helper_error" || got.Stats.KernelFWScanFlags != 9 {
		t.Fatalf("%+v", got.Stats)
	}
	if old := DefenseFromProto(&nodev1.DefenseReport{Stats: &nodev1.DefenseStats{Mode: "monitor"}}); old.Stats.KernelFW != "" {
		t.Fatalf("旧节点不报应是空串：%+v", old.Stats)
	}
}
