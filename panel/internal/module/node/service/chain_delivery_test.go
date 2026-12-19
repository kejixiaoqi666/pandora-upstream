package service

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// 入口节点带链式组时，订阅只出成员线路：一个成员一条，编号与组 id 带上，父节点自己的线不出。
func TestDeliverableFromRowsChainExpandsMembers(t *testing.T) {
	gid := uuid.New()
	rows := []repo.DeliveryNodeRow{{
		ID: uuid.New(), Name: "入口", NodeType: "mieru", Host: "entry.example.com", Port: 443,
		ProtocolConfig: `{}`, TrafficRate: decimal.NewFromInt(2), RateSchedule: "[]", CountryCode: "HK",
		Chain: &repo.DeliveryChain{GroupID: gid, Members: []repo.DeliveryChainMember{
			{Code: 1, Name: "落地一", CountryCode: "US", Factor: decimal.NewFromInt(1)},
			{Code: 5, Name: "落地二", Factor: decimal.RequireFromString("1.5")},
		}},
	}}
	got, err := deliverableFromRows(rows, nil, time.Now(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("应只出 2 条成员线路，得 %d", len(got))
	}
	if got[0].Name != "落地一" || got[0].ChainCode != 1 || got[0].ChainGroup != gid.String() {
		t.Fatalf("第一条不对：%+v", got[0])
	}
	if got[0].CountryCode != "US" || got[1].CountryCode != "" {
		t.Fatalf("香港入口下成员应保留各自的落地国家：得 %q、%q", got[0].CountryCode, got[1].CountryCode)
	}
	if got[1].ChainCode != 5 || got[1].TrafficRate != 3 {
		t.Fatalf("第二条编号或倍率不对：%+v", got[1])
	}
}

// 入口节点挂了启用的中转时，成员线路与普通节点同规矩：只出中转线时只走中转，否则入口一条、每条中转各一条，
// 多条时名称加「 · 入口名/中转名」；凭据身份（组、编号）与倍率（入口 × 成员）不随地址变。
func TestDeliverableFromRowsChainFollowsEntryRelays(t *testing.T) {
	gid := uuid.New()
	sni := "front.example.net"
	base := repo.DeliveryNodeRow{
		ID: uuid.New(), Name: "入口", NodeType: "vless", Host: "entry.example.com", Port: 24490,
		ProtocolConfig: `{"security":"reality","reality_settings":{"server_name":["origin.example.net","alt.example.net"]}}`,
		TrafficRate:    decimal.NewFromInt(2), RateSchedule: "[]",
		Relays: []repo.DeliveryRelay{
			{Name: "前置", Host: "relay1.example.com", Port: 443, SNI: &sni},
			{Name: "备用", Host: "relay2.example.com", Port: 8443},
		},
		Chain: &repo.DeliveryChain{GroupID: gid, Members: []repo.DeliveryChainMember{
			{Code: 1, Name: "落地一", Factor: decimal.NewFromInt(1)},
			{Code: 7, Name: "落地二", Factor: decimal.RequireFromString("1.5")},
		}},
	}
	type line struct {
		name, host string
		port, code int
		rate       float64
		sni        []any
	}
	parentSNI := []any{"origin.example.net", "alt.example.net"}
	check := func(t *testing.T, row repo.DeliveryNodeRow, want []line) {
		t.Helper()
		got, err := deliverableFromRows([]repo.DeliveryNodeRow{row}, nil, time.Now(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("应出 %d 条成员线路，得 %d：%+v", len(want), len(got), got)
		}
		for i, w := range want {
			n := got[i]
			if n.Name != w.name || n.Host != w.host || n.Port != w.port || n.ChainCode != w.code ||
				n.ChainGroup != gid.String() || n.TrafficRate != w.rate {
				t.Fatalf("第 %d 条不对：%+v，想要 %+v", i, n, w)
			}
			if names, _ := n.Config["server_names"].([]any); !reflect.DeepEqual(names, w.sni) {
				t.Fatalf("第 %d 条 SNI 应为 %v，得 %v", i, w.sni, n.Config["server_names"])
			}
		}
		// 中转线的 Config 是浅拷贝后改的，不能改到入口线的
		got[0].Config["probe"] = true
		for _, n := range got[1:] {
			if n.Port != got[0].Port && n.Config["probe"] != nil {
				t.Fatalf("中转线与入口线共用了同一份 Config")
			}
		}
	}

	t.Run("只出中转线", func(t *testing.T) {
		row := base
		row.RelayOnly = true
		check(t, row, []line{
			{"落地一 · 前置", "relay1.example.com", 443, 1, 2, []any{sni}},
			{"落地一 · 备用", "relay2.example.com", 8443, 1, 2, parentSNI},
			{"落地二 · 前置", "relay1.example.com", 443, 7, 3, []any{sni}},
			{"落地二 · 备用", "relay2.example.com", 8443, 7, 3, parentSNI},
		})
	})
	t.Run("只出中转线且只有一条中转时不加后缀", func(t *testing.T) {
		row := base
		row.RelayOnly = true
		row.Relays = base.Relays[:1]
		check(t, row, []line{
			{"落地一", "relay1.example.com", 443, 1, 2, []any{sni}},
			{"落地二", "relay1.example.com", 443, 7, 3, []any{sni}},
		})
	})
	t.Run("入口与中转都出", func(t *testing.T) {
		row := base
		row.Relays = base.Relays[:1]
		check(t, row, []line{
			{"落地一 · 入口", "entry.example.com", 24490, 1, 2, parentSNI},
			{"落地一 · 前置", "relay1.example.com", 443, 1, 2, []any{sni}},
			{"落地二 · 入口", "entry.example.com", 24490, 7, 3, parentSNI},
			{"落地二 · 前置", "relay1.example.com", 443, 7, 3, []any{sni}},
		})
	})
	t.Run("只出中转线但没有启用的中转时照常出入口", func(t *testing.T) {
		row := base
		row.RelayOnly = true
		row.Relays = nil
		check(t, row, []line{
			{"落地一", "entry.example.com", 24490, 1, 2, parentSNI},
			{"落地二", "entry.example.com", 24490, 7, 3, parentSNI},
		})
	})
}
