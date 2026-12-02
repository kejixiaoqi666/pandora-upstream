package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 解锁出口兜底：一个出口连续 3 次探测失败 → 入口文档去掉它的出站与指向它的规则（另一个出口照旧注入），
// 后台组上显示故障；连续 2 次成功 → 注回。非 shadowsocks 出口不探测、照旧注入。
func TestRouteExitFallbackPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	_, rdb := testkit.Redis(t)
	e.svc.rdb = rdb
	cdClearGlobal(t, ctx, e)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x05}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UsePSKDeriver(keys)
	srvL := e.readyServer(t, ctx, "落地机")
	e.enroll(t, ctx, srvL.ID)
	srvE := e.readyServer(t, ctx, "入口机")
	e.enroll(t, ctx, srvE.ID)
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 21100)
	if _, err := e.svc.ActivateNode(ctx, entry.ID, entry.RowVersion); err != nil {
		t.Fatal(err)
	}
	l1 := e.ssNode(t, ctx, srvL.ID, "落地1", 21101)
	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	mem1, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l1.ID})
	if err != nil {
		t.Fatal(err)
	}
	rg, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: e.name("解锁")})
	if err != nil {
		t.Fatal(err)
	}
	ss := func(tag, host string) RoutingOutbound {
		return RoutingOutbound{Tag: tag, Type: "shadowsocks", Settings: json.RawMessage(
			`{"server":"` + host + `","server_port":8388,"method":"chacha20-ietf-poly1305","password":"x"}`)}
	}
	if _, err := e.svc.SetGroupRouting(ctx, rg.ID, rg.RowVersion, RoutingInput{
		Outbounds: []RoutingOutbound{ss("us", "us.example.net"), ss("hk", "hk.example.net"),
			{Tag: "sk", Type: "socks", Settings: json.RawMessage(`{"server":"sk.example.net","server_port":1080}`)}},
		Routes: []RoutingRule{
			{Priority: 10, Matcher: json.RawMessage(`{"domain_suffix":["netflix.com"]}`), OutboundTag: "us", Enabled: true},
			{Priority: 20, Matcher: json.RawMessage(`{"domain_suffix":["tvb.com"]}`), OutboundTag: "hk", Enabled: true},
			{Priority: 30, Matcher: json.RawMessage(`{"domain_suffix":["x.example.com"]}`), OutboundTag: "sk", Enabled: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PatchChainMember(ctx, mem1.ID, ChainMemberPatch{RowVersion: mem1.RowVersion, RouteGroup: OptionalUUID{Set: true, Value: &rg.ID}}); err != nil {
		t.Fatal(err)
	}
	cur, err := e.svc.GetChainGroup(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err := e.svc.PatchChainGroup(ctx, gid, ChainGroupPatch{RowVersion: cur.RowVersion, RouteEnabled: &on}); err != nil {
		t.Fatal(err)
	}

	usDown := true
	probed := map[string]int{}
	var probedMu sync.Mutex // 各出口并行探测（routeExitProbeParallel）
	e.svc.probeExit = func(_ context.Context, o model.NodeOutbound) error {
		probedMu.Lock()
		probed[o.Tag]++
		probedMu.Unlock()
		if o.Tag == "us" && usDown {
			return errors.New("connection refused")
		}
		return nil
	}
	docText := func() string {
		t.Helper()
		m, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srvE.ID})
		if err != nil {
			t.Fatal(err)
		}
		d := cdFindDoc(m[srvE.ID], entry.ID)
		if d.JSON == nil {
			t.Fatal("入口节点没有配置文档")
		}
		return string(d.JSON)
	}
	exits := func() map[string]string {
		t.Helper()
		g, err := e.svc.GetChainGroup(ctx, gid)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, x := range g.RouteExits {
			out[x.Tag] = x.State
		}
		return out
	}
	probe := func() {
		t.Helper()
		if err := e.svc.ProbeRouteExits(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := exits(); got["us"] != "pending" || got["hk"] != "pending" || got["sk"] != "unprobed" {
		t.Fatalf("还没探测时：%v", got)
	}
	full := docText()
	if !strings.Contains(full, `"cr-us"`) || !strings.Contains(full, "netflix.com") {
		t.Fatalf("没有故障时应全部注入：%s", full)
	}

	// 失败两次还不算故障
	probe()
	probe()
	if docText() != full || exits()["us"] != "ok" {
		t.Fatalf("两次失败不该切：%v", exits())
	}
	probe()
	if probed["sk"] != 0 || probed["us"] != 3 {
		t.Fatalf("只探测 shadowsocks：%v", probed)
	}
	doc := docText()
	if strings.Contains(doc, `"cr-us"`) || strings.Contains(doc, "netflix.com") || !strings.Contains(doc, `"cr-hk"`) ||
		!strings.Contains(doc, "tvb.com") || !strings.Contains(doc, `"cr-sk"`) {
		t.Fatalf("us 故障后应只去掉它的出站与规则：%s", doc)
	}
	if got := exits(); got["us"] != "down" || got["hk"] != "ok" {
		t.Fatalf("后台应显示 us 故障：%v", got)
	}

	// 恢复：一次成功不够，两次注回
	usDown = false
	probe()
	if strings.Contains(docText(), `"cr-us"`) {
		t.Fatal("一次成功不该注回")
	}
	probe()
	if docText() != full || exits()["us"] != "ok" {
		t.Fatalf("两次成功应注回：%v", exits())
	}
}
