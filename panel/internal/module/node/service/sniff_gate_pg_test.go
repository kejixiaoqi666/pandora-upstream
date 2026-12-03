package service

// 按需嗅探的能力门（真库）：用了 app_protocol 条件的节点要服务器全部在线实例报了 sniff_v1 才下发，否则跳过并写原因；
// 同一台服务器上只用域名条件的节点不受影响。

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSniffGateConfigDocsPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	srv := rtServer(t, ctx, e, "ready")
	sniffed := rtNode(t, ctx, e, srv, "active", 20300)
	plain := rtNode(t, ctx, e, srv, "active", 20301)
	setRoutes := func(id uuid.UUID, matcher string) {
		t.Helper()
		if _, err := e.svc.SetNodeRouting(ctx, id, rtNodeVersion(t, ctx, e, id), RoutingInput{
			Routes: []RoutingRule{rule(matcher, "block")},
		}); err != nil {
			t.Fatal(err)
		}
	}
	setRoutes(sniffed, `{"app_protocol":["BitTorrent"]}`)
	setRoutes(plain, `{"domain_suffix":["example.com"]}`)

	check := func(wantSniffed bool) {
		t.Helper()
		out, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{srv})
		if err != nil {
			t.Fatal(err)
		}
		if cdFindDoc(out[srv], plain).NodeID != plain {
			t.Fatal("只用域名条件的节点不该被嗅探门拦")
		}
		d := cdFindDoc(out[srv], sniffed)
		if wantSniffed {
			if d.NodeID != sniffed || !strings.Contains(string(d.JSON), `"app_protocol"`) {
				t.Fatalf("报了 sniff_v1 应下发带 app_protocol 的文档：%s", d.JSON)
			}
			if _, ok := skips[sniffed]; ok {
				t.Fatalf("报了 sniff_v1 不该跳过：%+v", skips[sniffed])
			}
			return
		}
		if d.NodeID == sniffed {
			t.Fatal("没报 sniff_v1 不该下发用了 app_protocol 的节点")
		}
		if skips[sniffed].Reason != nodeSniffUnsupportedMsg {
			t.Fatalf("跳过原因不对：%+v", skips[sniffed])
		}
	}
	check(false) // 不在线
	hopSessions(t, e, srv, FeatureUsersDelta)
	check(false) // 旧节点端
	hopSessions(t, e, srv, FeatureUsersDelta, FeatureSniff)
	check(true)
}
