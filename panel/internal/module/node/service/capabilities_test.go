package service

import (
	"slices"
	"testing"
)

// 面板会协商的每项能力在后台都有说明（新加能力忘了登记就红）。
func TestCapabilitiesCoverPanelFeatures(t *testing.T) {
	want := append(slices.Clone(panelFeatures), FeatureAccessV1, FeatureAudit)
	var have []string
	for _, d := range nodeCapabilities {
		if d.label == "" || d.missing == "" {
			t.Errorf("%s 缺中文名或说明", d.code)
		}
		have = append(have, d.code)
	}
	for _, f := range want {
		if !slices.Contains(have, f) {
			t.Errorf("能力 %s 没登记在 nodeCapabilities", f)
		}
	}
	if len(have) != len(want) {
		t.Errorf("nodeCapabilities 有 %d 项，协商的能力有 %d 项：%v / %v", len(have), len(want), have, want)
	}
}

func TestCapabilitiesOf(t *testing.T) {
	byCode := func(vs []CapabilityView) map[string]CapabilityView {
		m := map[string]CapabilityView{}
		for _, v := range vs {
			m[v.Code] = v
		}
		return m
	}
	// 新版节点端、面板开了访问留证：全部支持，没有原因
	full := byCode(capabilitiesOf(SessionTransportFacts{
		Features: []string{FeatureUsersDelta, FeatureUpgradeV1, FeatureRevertV1, FeatureUpgradePreflight, FeatureDefenseV1, FeatureHy2Hop, FeatureAccessV1,
			FeatureProtoHY3, FeatureProtoFless, FeatureProtoFraw, FeatureFrawMedia, FeatureSSUoT, FeatureBandwidthLimit, FeatureRuleSets,
			FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP, FeatureAudit, FeatureConnLimit, FeatureSniff, FeatureRealitySIDMark, FeatureChainExternal, FeatureOutboundProto}, DNSKnown: true,
	}))
	for code, v := range full {
		if !v.Supported || v.Reason != "" {
			t.Errorf("%s 应支持且无原因：%+v", code, v)
		}
	}
	if len(full) != len(nodeCapabilities)+1 {
		t.Fatalf("应列出 %d 项，得到 %d", len(nodeCapabilities)+1, len(full))
	}
	// 旧版节点端：只有名单增量，没声明访问留证
	old := byCode(capabilitiesOf(SessionTransportFacts{Features: []string{FeatureUsersDelta}}))
	if !old[FeatureUsersDelta].Supported {
		t.Error("名单增量应支持")
	}
	for _, code := range []string{FeatureDefenseV1, FeatureUpgradeV1, FeatureHy2Hop, FeatureConnLimit, capabilityDNSList} {
		if v := old[code]; v.Supported || v.Reason == "" {
			t.Errorf("%s 应不支持且有原因：%+v", code, v)
		}
	}
	notNegotiated := "这条连接建立时面板没开访问留证，没协商这一项；开关打开后机器会重连，重新协商"
	// 节点端没声明：怪节点端，不管面板开没开
	if got := old[FeatureAccessV1].Reason; got == "" || got == notNegotiated {
		t.Errorf("节点端不支持访问留证时原因不对：%q", got)
	}
	// 节点端声明了、这条流没协商上：看的是这条流的协商结果（建流时面板没开），不是现在的开关
	if got := byCode(capabilitiesOf(SessionTransportFacts{AccessOffered: true}))[FeatureAccessV1]; got.Supported || got.Reason != notNegotiated {
		t.Errorf("建流时面板没开访问留证，原因应怪面板：%+v", got)
	}
}
