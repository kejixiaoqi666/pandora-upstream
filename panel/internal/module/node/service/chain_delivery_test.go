package service

import (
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

func TestDeliverableFromRowsChainFollowsEntryRelays(t *testing.T) {
	gid := uuid.New()
	sni := "front.example.net"
	base := repo.DeliveryNodeRow{
		ID: uuid.New(), Name: "入口", NodeType: "vless", Host: "entry.example.com", Port: 24490,
		ProtocolConfig: `{"security":"reality","reality_settings":{"server_name":["origin.example.net"]}}`,
		TrafficRate:    decimal.NewFromInt(1), RateSchedule: "[]",
		Relays: []repo.DeliveryRelay{{Name: "前置", Host: "entry.example.com", Port: 443, SNI: &sni}},
		Chain: &repo.DeliveryChain{GroupID: gid, Members: []repo.DeliveryChainMember{
			{Code: 1, Name: "落地一", Factor: decimal.NewFromInt(1)},
			{Code: 2, Name: "落地二", Factor: decimal.NewFromInt(1)},
		}},
	}

	only := base
	only.RelayOnly = true
	got, err := deliverableFromRows([]repo.DeliveryNodeRow{only}, nil, time.Now(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("只出中转时每个成员应只有一条中转线，得 %d", len(got))
	}
	for _, n := range got {
		if n.Port != 443 || n.ChainCode == 0 {
			t.Fatalf("成员线路应走中转端口并保留链式编号：%+v", n)
		}
		names, _ := n.Config["server_names"].([]any)
		if len(names) != 1 || names[0] != sni {
			t.Fatalf("成员线路应用中转的 SNI，得 %v", n.Config["server_names"])
		}
	}
	if got[0].Name != "落地一" || got[1].Name != "落地二" {
		t.Fatalf("单一地址时成员名不应加后缀：%q、%q", got[0].Name, got[1].Name)
	}

	both := base
	got, err = deliverableFromRows([]repo.DeliveryNodeRow{both}, nil, time.Now(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("不限只出中转时每个成员应有入口与中转各一条，得 %d", len(got))
	}
	if got[0].Port != 24490 || got[1].Port != 443 || got[0].Name == got[1].Name {
		t.Fatalf("两条地址的端口或名称不对：%+v / %+v", got[0], got[1])
	}
}
