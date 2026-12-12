package service

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

// 外部落地成员：不建内部链路，入口文档里 chain-<编号> 出站直接是填的外部出站，和自己的落地并存；
// 名称必填、不能和落地节点同时给、自己的落地不能改成外部；改外部出站后文档跟着变。
func TestChainExternalMemberPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x03}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UsePSKDeriver(keys)

	srvL := e.readyServer(t, ctx, "落地机")
	e.enroll(t, ctx, srvL.ID)
	srvE := e.readyServer(t, ctx, "入口机")
	e.enroll(t, ctx, srvE.ID)
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 21000)
	if _, err := e.svc.ActivateNode(ctx, entry.ID, entry.RowVersion); err != nil {
		t.Fatal(err)
	}
	l1 := e.ssNode(t, ctx, srvL.ID, "落地1", 21001)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	ss := &ChainExternal{Type: "ss", Settings: json.RawMessage(`{"server":"ext.example","server_port":8388,"method":"aes-128-gcm","password":"pw1"}`)}
	name := "外部甲"

	// 拒绝的输入
	if _, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: ss}); err == nil {
		t.Fatal("外部落地没填名称应拒绝")
	}
	if _, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: ss, LandingNodeID: l1.ID, Name: &name}); err == nil {
		t.Fatal("外部落地同时给落地节点应拒绝")
	}
	if _, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{}); err == nil {
		t.Fatal("两样都不给应拒绝")
	}

	inner, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l1.ID})
	if err != nil {
		t.Fatal(err)
	}
	ext, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{External: ss, Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if ext.LinkNodeID != nil || ext.LinkPort != nil || ext.LandingNodeID != uuid.Nil || ext.External == nil || ext.External.Type != "shadowsocks" {
		t.Fatalf("外部成员不该有链路、落地节点：%+v", ext)
	}

	outByTag := func() map[string]map[string]any {
		t.Helper()
		m, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srvE.ID})
		if err != nil {
			t.Fatal(err)
		}
		d := cdFindDoc(m[srvE.ID], entry.ID)
		var body map[string]any
		if err := json.Unmarshal(d.JSON, &body); err != nil {
			t.Fatal(err)
		}
		chain, _ := body["chain"].(map[string]any)
		if members, _ := chain["members"].([]any); len(members) != 2 {
			t.Fatalf("应有两个成员：%v", body["chain"])
		}
		out := map[string]map[string]any{}
		for _, o := range body["outbounds"].([]any) {
			om := o.(map[string]any)
			out[om["tag"].(string)] = om
		}
		return out
	}
	outs := outByTag()
	got := outs[fmt.Sprintf("chain-%d", ext.Code)]
	set, _ := got["settings"].(map[string]any)
	if got["type"] != "shadowsocks" || set["server"] != "ext.example" || set["server_port"] != float64(8388) || set["password"] != "pw1" {
		t.Fatalf("外部成员的出站不对：%v", got)
	}
	if outs[fmt.Sprintf("chain-%d", inner.Code)]["settings"].(map[string]any)["method"] != chainLinkCipher {
		t.Fatal("自己的落地照旧走内部链路")
	}

	// 改外部出站：换成 socks，文档跟着变
	socks := &ChainExternal{Type: "socks5", Settings: json.RawMessage(`{"server":"s.example","server_port":1080}`)}
	ext, err = e.svc.PatchChainMember(ctx, ext.ID, ChainMemberPatch{RowVersion: ext.RowVersion, External: socks})
	if err != nil {
		t.Fatal(err)
	}
	if got := outByTag()[fmt.Sprintf("chain-%d", ext.Code)]; got["type"] != "socks" || got["settings"].(map[string]any)["server"] != "s.example" {
		t.Fatalf("改后的出站不对：%v", got)
	}
	// 外部成员不能清空名称；自己的落地不能改成外部
	if _, err := e.svc.PatchChainMember(ctx, ext.ID, ChainMemberPatch{RowVersion: ext.RowVersion, Name: OptionalString{Set: true}}); err == nil {
		t.Fatal("外部成员清空名称应拒绝")
	}
	cur, _, err := e.svc.repo.ChainMemberByID(ctx, inner.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PatchChainMember(ctx, inner.ID, ChainMemberPatch{RowVersion: cur.RowVersion, External: socks}); err == nil {
		t.Fatal("自己的落地改成外部应拒绝")
	}

	// 删外部成员：没有链路要回收，照常删掉
	if err := e.svc.RemoveChainMember(ctx, ext.ID, ext.RowVersion); err != nil {
		t.Fatal(err)
	}
}
