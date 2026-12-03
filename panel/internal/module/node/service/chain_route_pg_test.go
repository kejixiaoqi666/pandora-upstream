package service

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 链式组路由（00180，00181 起按落地各选）：组开关打开时，入口文档前面是各路由组规则的副本（原条件 + chain_code=选了它的落地编号），
// 出站改名 cr-<原名>、第二个路由组 cr2-<原名> 接在末尾，其后才是 chain_code 兜底；没选路由组的落地只走兜底。
// 某个路由组过不了能力门时只跳过它，别的路由组照常注入，并在组上给出原因；关掉开关或删掉路由组即回原链式。
func TestChainRouteGroupPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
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
	l2 := e.ssNode(t, ctx, srvL.ID, "落地2", 21002)
	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	m1, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l1.ID})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l2.ID})
	if err != nil {
		t.Fatal(err)
	}

	rg, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: e.name("解锁")})
	if err != nil {
		t.Fatal(err)
	}
	setRouting := func(in RoutingInput) {
		t.Helper()
		w, err := e.svc.SetGroupRouting(ctx, rg.ID, rg.RowVersion, in)
		if err != nil {
			t.Fatal(err)
		}
		rg.RowVersion = w.RowVersion
	}
	ssOut := RoutingOutbound{Tag: "nf", Type: "shadowsocks", Settings: json.RawMessage(`{"server":"unlock.example.net","server_port":8388,"method":"chacha20-ietf-poly1305","password":"x"}`)}
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut},
		Routes: []RoutingRule{
			{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "nf", Enabled: true},
			{Priority: 20, Matcher: json.RawMessage(`{"domain_suffix":["ads.example.com"]}`), OutboundTag: "block", Enabled: true},
			{Priority: 30, Matcher: json.RawMessage(`{"domain_suffix":["off.example.com"]}`), OutboundTag: "nf", Enabled: false},
		},
	})

	docOf := func() map[string]any {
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
		return body
	}
	tags := func(body map[string]any) []string {
		var out []string
		for _, o := range body["outbounds"].([]any) {
			out = append(out, o.(map[string]any)["tag"].(string))
		}
		return out
	}
	plain := docOf()
	plainJSON, _ := json.Marshal(plain)
	if len(plain["routes"].([]any)) != 2 || strings.Contains(string(plainJSON), "cr-") {
		t.Fatalf("没开路由时只有链式兜底：%s", plainJSON)
	}

	patch := func(p ChainGroupPatch) (ChainGroup, error) {
		t.Helper()
		cur, err := e.svc.GetChainGroup(ctx, gid)
		if err != nil {
			t.Fatal(err)
		}
		p.RowVersion = cur.RowVersion
		return e.svc.PatchChainGroup(ctx, gid, p)
	}
	pick := func(mid uuid.UUID, rgID *uuid.UUID) (ChainMember, error) {
		t.Helper()
		cur, err := e.svc.GetChainGroup(ctx, gid)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range cur.Members {
			if m.ID == mid {
				return e.svc.PatchChainMember(ctx, mid, ChainMemberPatch{RowVersion: m.RowVersion, RouteGroup: OptionalUUID{Set: true, Value: rgID}})
			}
		}
		t.Fatalf("组里没有成员 %s", mid)
		return ChainMember{}, nil
	}
	codesOf := func(r any) string {
		b, _ := json.Marshal(r.(map[string]any)["matcher"].(map[string]any)["chain_code"])
		return string(b)
	}
	on, off := true, false

	// 没有落地选路由组就打开：422
	if _, err := patch(ChainGroupPatch{RouteEnabled: &on}); !isValidation(err) {
		t.Fatalf("没有落地选路由组就打开应 422：%v", err)
	}
	// 落地选了不存在的组：422
	ghost := uuid.New()
	if _, err := pick(m1.ID, &ghost); !isValidation(err) {
		t.Fatalf("不存在的组应 422：%v", err)
	}
	// 落地 1 选组、开关没开：文档不变
	if _, err := pick(m1.ID, &rg.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(docOf()); !bytes.Equal(got, plainJSON) {
		t.Fatalf("只选组不开不该改文档：%s", got)
	}

	// 打开：两条启用规则复制在最前，只带落地 1 的编号；落地 2 没选，只有兜底
	g, err := patch(ChainGroupPatch{RouteEnabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !g.RouteEnabled || g.Members[0].RouteGroupID == nil || *g.Members[0].RouteGroupID != rg.ID || g.Members[1].RouteGroupID != nil || g.RouteNote != "" {
		t.Fatalf("组上应显示已开、只有落地 1 选了组、无原因：%+v", g)
	}
	body := docOf()
	routes := body["routes"].([]any)
	if len(routes) != 4 {
		t.Fatalf("应为 2 条路由组规则 + 2 条链式兜底：%v", routes)
	}
	only1, _ := json.Marshal([]int{m1.Code})
	for i, want := range []struct{ out, suffix string }{{"cr-nf", "netflix.com"}, {"block", "ads.example.com"}} {
		r := routes[i].(map[string]any)
		mt := r["matcher"].(map[string]any)
		if r["outbound"] != want.out || mt["domain_suffix"].([]any)[0] != want.suffix || codesOf(r) != string(only1) {
			t.Fatalf("第 %d 条规则不对：%v", i, r)
		}
	}
	for i, m := range []ChainMember{m1, m2} {
		r := routes[2+i].(map[string]any)
		if r["matcher"].(map[string]any)["chain_code"] != float64(m.Code) {
			t.Fatalf("链式兜底应排在路由组规则后面：%v", routes)
		}
	}
	if got := tags(body); len(got) != 3 || got[2] != "cr-nf" {
		t.Fatalf("出站应为两个链式 + cr-nf：%v", got)
	}
	if len(g.RouteExits) != 1 || g.RouteExits[0].Tag != "nf" {
		t.Fatalf("组卡片上应列出落地所选路由组的出口：%+v", g.RouteExits)
	}

	// 落地 2 选另一个路由组（出口同名 nf、指向别处）：各自只带自己的编号，第二个路由组的出站叫 cr2-nf
	rg2, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: e.name("解锁2")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGroupRouting(ctx, rg2.ID, rg2.RowVersion, RoutingInput{
		Outbounds: []RoutingOutbound{{Tag: "nf", Type: "shadowsocks", Settings: json.RawMessage(`{"server":"unlock2.example.net","server_port":8388,"method":"chacha20-ietf-poly1305","password":"x"}`)}},
		Routes:    []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["hulu.com"]}`), OutboundTag: "nf", Enabled: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pick(m2.ID, &rg2.ID); err != nil {
		t.Fatal(err)
	}
	body = docOf()
	routes = body["routes"].([]any)
	if len(routes) != 5 {
		t.Fatalf("应为 1 + 2 条路由组规则 + 2 条兜底：%v", routes)
	}
	only2, _ := json.Marshal([]int{m2.Code})
	byOut := map[string]string{}
	for _, r := range routes[:3] {
		byOut[r.(map[string]any)["outbound"].(string)] = codesOf(r)
	}
	if byOut["cr-nf"] != string(only1) || byOut["cr2-nf"] != string(only2) || byOut["block"] != string(only1) {
		t.Fatalf("两个路由组应各管自己的落地：%v", routes[:3])
	}
	if got := tags(body); len(got) != 4 || got[2] != "cr-nf" || got[3] != "cr2-nf" {
		t.Fatalf("出站应为两个链式 + cr-nf + cr2-nf：%v", got)
	}
	bodyJSON, _ := json.Marshal(body)
	if !strings.Contains(string(bodyJSON), "unlock2.example.net") {
		t.Fatalf("cr2-nf 应指向第二个路由组的出口：%s", bodyJSON)
	}

	// 路由组 1 改成经出站组出；服务器没报 outbound_group_v1：只跳过路由组 1，路由组 2 照常注入（此时它是第一个，叫 cr-nf），组上给原因
	groupOut := RoutingOutbound{Tag: "fb", Type: "group", Settings: json.RawMessage(`{"members":["nf"],"strategy":"fallback"}`)}
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut, groupOut},
		Routes:    []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "fb", Enabled: true}},
	})
	body = docOf()
	routes = body["routes"].([]any)
	if len(routes) != 3 || routes[0].(map[string]any)["outbound"] != "cr-nf" || codesOf(routes[0]) != string(only2) {
		t.Fatalf("能力门不过只跳过路由组 1：%v", routes)
	}
	g, err = e.svc.GetChainGroup(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(g.RouteNote, chainRouteNotePrefix) || !strings.Contains(g.RouteNote, nodeGroupUnsupportedMsg) {
		t.Fatalf("组上应写明没生效的原因：%q", g.RouteNote)
	}
	// 路由组 1 改用「国家/地区」条件；服务器没报 rule_sets_v1：原因是版本不支持，不去取网段数据
	// （测试环境没装城市库，先取数据的话原因会变成没有城市库）
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut},
		Routes:    []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"geoip":["us"]}`), OutboundTag: "nf", Enabled: true}},
	})
	if got := tags(docOf()); len(got) != 3 || got[2] != "cr-nf" {
		t.Fatalf("规则集不支持时只跳过路由组 1：%v", got)
	}
	if g, _ = e.svc.GetChainGroup(ctx, gid); g.RouteNote != chainRouteNotePrefix+nodeRuleSetsUnsupportedMsg {
		t.Fatalf("规则集不支持的原因不对：%q", g.RouteNote)
	}
	// 服务器报了 outbound_group_v1：经出站组的路由组 1 与路由组 2 都注入，组成员跟着改名
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut, groupOut},
		Routes:    []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "fb", Enabled: true}},
	})
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, srvE.ID, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	sess, err := m.OpenInstanceVerified(ctx, srvE.ID, srvE.ID, Hello{Features: []string{FeatureOutboundGroup}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close(ErrSessionPeerGone) })
	body = docOf()
	if got := tags(body); len(got) != 5 || got[2] != "cr-nf" || got[3] != "cr-fb" || got[4] != "cr2-nf" {
		t.Fatalf("支持出站组后两个路由组都应注入：%v", got)
	}
	for _, o := range body["outbounds"].([]any) {
		if o := o.(map[string]any); o["tag"] == "cr-fb" {
			if mb, _ := json.Marshal(o["settings"].(map[string]any)["members"]); string(mb) != `["cr-nf"]` {
				t.Fatalf("出站组成员应跟着改名：%s", mb)
			}
		}
	}
	if g, _ = e.svc.GetChainGroup(ctx, gid); g.RouteNote != "" {
		t.Fatalf("生效后不该有原因：%q", g.RouteNote)
	}
	// 路由组 1 换回原样，后面接着用
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut},
		Routes:    []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "nf", Enabled: true}},
	})

	// 落地 2 取消选择：只剩路由组 1
	if _, err := pick(m2.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := tags(docOf()); len(got) != 3 || got[2] != "cr-nf" {
		t.Fatalf("落地 2 不选后只剩路由组 1：%v", got)
	}

	// 各落地勾选组内规则（迁移 00182）：路由组 1 两条规则，两个落地都选它
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut},
		Routes: []RoutingRule{
			{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "nf", Enabled: true},
			{Priority: 20, Matcher: json.RawMessage(`{"domain_suffix":["ads.example.com"]}`), OutboundTag: "block", Enabled: true},
		},
	})
	if _, err := pick(m2.ID, &rg.ID); err != nil {
		t.Fatal(err)
	}
	gr, err := e.svc.GetGroupRouting(ctx, rg.ID)
	if err != nil {
		t.Fatal(err)
	}
	keyOf := map[string]string{}
	for _, r := range gr.Routes {
		keyOf[r.OutboundTag] = RouteRuleKey(r.OutboundTag, r.Matcher)
	}
	turnOff := func(mid uuid.UUID, keys []string) (ChainMember, error) {
		t.Helper()
		cur, err := e.svc.GetChainGroup(ctx, gid)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range cur.Members {
			if m.ID == mid {
				return e.svc.PatchChainMember(ctx, mid, ChainMemberPatch{RowVersion: m.RowVersion, RouteRulesOff: &keys})
			}
		}
		t.Fatalf("组里没有成员 %s", mid)
		return ChainMember{}, nil
	}
	ruleCodes := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, r := range docOf()["routes"].([]any) {
			if _, isChain := r.(map[string]any)["matcher"].(map[string]any)["chain_code"].([]any); isChain {
				out[r.(map[string]any)["outbound"].(string)] = codesOf(r)
			}
		}
		return out
	}
	both, _ := json.Marshal([]int{m1.Code, m2.Code})
	if got := ruleCodes(); got["cr-nf"] != string(both) || got["block"] != string(both) {
		t.Fatalf("默认全开，两条规则都带两个落地：%v", got)
	}
	// 落地 2 关掉 Netflix：这条只剩落地 1，广告规则仍是两个
	if m, err := turnOff(m2.ID, []string{keyOf["nf"]}); err != nil || len(m.RouteRulesOff) != 1 {
		t.Fatalf("关规则失败：%v %+v", err, m)
	}
	if got := ruleCodes(); got["cr-nf"] != string(only1) || got["block"] != string(both) {
		t.Fatalf("落地 2 关掉 Netflix 后不对：%v", got)
	}
	// 路由组整体重存（顺序变、内容不变）：键不变，关掉的仍生效
	setRouting(RoutingInput{
		Outbounds: []RoutingOutbound{ssOut},
		Routes: []RoutingRule{
			{Priority: 5, Matcher: json.RawMessage(`{ "domain_suffix" : [ "ads.example.com" ] }`), OutboundTag: "block", Enabled: true},
			{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "nf", Enabled: true},
		},
	})
	if got := ruleCodes(); got["cr-nf"] != string(only1) || got["block"] != string(both) {
		t.Fatalf("重存后关掉的规则应照旧关着：%v", got)
	}
	// 两个落地都关掉 Netflix：这条不注入
	if _, err := turnOff(m1.ID, []string{keyOf["nf"]}); err != nil {
		t.Fatal(err)
	}
	if got := ruleCodes(); got["cr-nf"] != "" || got["block"] != string(both) {
		t.Fatalf("都关掉的规则不该注入：%v", got)
	}
	// 全部规则都关：路由组整个不注入
	if _, err := turnOff(m1.ID, []string{keyOf["nf"], keyOf["block"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := turnOff(m2.ID, []string{keyOf["block"], keyOf["nf"], keyOf["nf"]}); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(docOf()); !bytes.Equal(got, plainJSON) {
		t.Fatalf("规则全关应回原链式：%s", got)
	}
	// 不属于所选路由组的键、乱写的键：422
	for _, bad := range [][]string{{"0123456789abcdef"}, {"not-a-key"}} {
		if _, err := turnOff(m1.ID, bad); !isValidation(err) {
			t.Fatalf("非法规则键 %v 应 422：%v", bad, err)
		}
	}
	// 换路由组：关掉的清空；没选路由组时不能关规则
	if m, err := pick(m2.ID, &rg2.ID); err != nil || len(m.RouteRulesOff) != 0 {
		t.Fatalf("换路由组应清空关掉的规则：%v %+v", err, m)
	}
	if _, err := pick(m2.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := turnOff(m2.ID, []string{keyOf["nf"]}); !isValidation(err) {
		t.Fatalf("没选路由组时关规则应 422：%v", err)
	}
	// 落地 1 恢复全开，后面的步骤照旧
	if _, err := turnOff(m1.ID, []string{}); err != nil {
		t.Fatal(err)
	}

	// 关掉开关：回原链式
	if _, err := patch(ChainGroupPatch{RouteEnabled: &off}); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(docOf()); !bytes.Equal(got, plainJSON) {
		t.Fatalf("关掉应回原链式：%s", got)
	}

	// 再打开后删掉路由组：成员引用置空，回原链式
	if _, err := patch(ChainGroupPatch{RouteEnabled: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteRouteGroup(ctx, rg.ID, rg.RowVersion); err != nil {
		t.Fatal(err)
	}
	g, err = e.svc.GetChainGroup(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	if g.Members[0].RouteGroupID != nil {
		t.Fatalf("删组后成员引用应置空：%+v", g.Members[0])
	}
	if got, _ := json.Marshal(docOf()); !bytes.Equal(got, plainJSON) {
		t.Fatalf("删组后应回原链式：%s", got)
	}
}

func isValidation(err error) bool {
	var e *errs.Error
	return errors.As(err, &e) && e.Code == errs.ValidationFailed
}
