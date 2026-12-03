package service

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

// 入口节点的配置文档带 chain 段（按编号排序、密码为 iPSK:uPSK）；停用的成员不出现；非入口节点没有这个键；摘要随之变化。
func TestServerConfigsChainSectionPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x02}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UsePSKDeriver(keys)

	srvL := e.readyServer(t, ctx, "落地机")
	e.enroll(t, ctx, srvL.ID)
	srvE := e.readyServer(t, ctx, "入口机")
	e.enroll(t, ctx, srvE.ID)
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 20000)
	if _, err := e.svc.ActivateNode(ctx, entry.ID, entry.RowVersion); err != nil {
		t.Fatal(err)
	}
	l1 := e.ssNode(t, ctx, srvL.ID, "落地1", 20001)
	l2 := e.ssNode(t, ctx, srvL.ID, "落地2", 20002)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	docOf := func() (NodeConfigDoc, map[string]any) {
		t.Helper()
		m, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srvE.ID})
		if err != nil {
			t.Fatal(err)
		}
		d := cdFindDoc(m[srvE.ID], entry.ID)
		if d.JSON == nil {
			t.Fatal("入口节点没有配置文档")
		}
		var body map[string]any
		if err := json.Unmarshal(d.JSON, &body); err != nil {
			t.Fatal(err)
		}
		return d, body
	}

	before, body := docOf()
	if _, ok := body["chain"]; ok {
		t.Fatal("没有成员时不该带 chain")
	}

	m1, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l1.ID})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l2.ID})
	if err != nil {
		t.Fatal(err)
	}
	after, body := docOf()
	chain, _ := body["chain"].(map[string]any)
	members, _ := chain["members"].([]any)
	outs, _ := body["outbounds"].([]any)
	routes, _ := body["routes"].([]any)
	if len(members) != 2 || len(outs) != 2 || len(routes) != 2 || after.SHA256 == before.SHA256 || chain["group_id"] != gid.String() || body["final"] != "direct" {
		t.Fatalf("应有两个成员、出站、路由且摘要变化：%v", body)
	}
	for i, m := range []ChainMember{m1, m2} {
		tag := fmt.Sprintf("chain-%d", m.Code)
		out := outs[i].(map[string]any)
		set := out["settings"].(map[string]any)
		want, _ := chainLinkPassword(keys, *m.LinkNodeID)
		if members[i].(map[string]any)["code"] != float64(m.Code) || out["tag"] != tag || out["type"] != "shadowsocks" ||
			set["server_port"] != float64(*m.LinkPort) || set["method"] != chainLinkCipher || set["password"] != want || set["server"] == "" {
			t.Fatalf("第 %d 个出站不对：%v 期望密码 %s", i, out, want)
		}
		rt := routes[i].(map[string]any)
		if rt["outbound"] != tag || rt["matcher"].(map[string]any)["chain_code"] != float64(m.Code) {
			t.Fatalf("第 %d 条路由不对：%v", i, rt)
		}
	}
	if outs[0].(map[string]any)["settings"].(map[string]any)["password"] == outs[1].(map[string]any)["settings"].(map[string]any)["password"] {
		t.Fatal("不同链路的密码不该相同")
	}

	// 停用一个成员：它从文档里消失
	off := false
	if _, err := e.svc.PatchChainMember(ctx, m1.ID, ChainMemberPatch{RowVersion: m1.RowVersion, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	_, body = docOf()
	chain, _ = body["chain"].(map[string]any)
	members, _ = chain["members"].([]any)
	if len(members) != 1 || members[0].(map[string]any)["code"] != float64(m2.Code) {
		t.Fatalf("停用后只剩第二个：%v", body["chain"])
	}

	// 落地机上的节点不带 chain
	m, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srvL.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range m[srvL.ID] {
		if bytes.Contains(d.JSON, []byte(`"chain"`)) {
			t.Fatalf("非入口节点不该有 chain：%s", d.JSON)
		}
	}
}

// uPSK 派生与节点端 kernel 的同名算法相同；两边各有这一条向量，改一边要两边一起改。
func TestSS2022UserPSKVector(t *testing.T) {
	got := hex.EncodeToString(ss2022UserPSK("11111111-2222-3333-4444-555555555555", 32))
	if got != "a595971806a242a3733a8bfc9b03f561f118a1d5a6bf420464549783751d1477" {
		t.Fatalf("uPSK 向量变了：%s", got)
	}
}
