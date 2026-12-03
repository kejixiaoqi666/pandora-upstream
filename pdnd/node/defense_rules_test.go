package node

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/aegispanel/nodeapi/defrules"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// rulesKernel 记下收到的规则包，按 failWith 决定是否拒绝。
type rulesKernel struct {
	*defenseKernel
	got      []core.PanelDefenseRules
	consumer []string
	failWith error
}

func (k *rulesKernel) ApplyPanelRules(consumer string, r core.PanelDefenseRules) (core.RulesResult, error) {
	if k.failWith != nil {
		return core.RulesResult{}, k.failWith
	}
	k.consumer = append(k.consumer, consumer)
	k.got = append(k.got, r)
	return core.RulesResult{Seq: 3, Rules: 2}, nil
}

func rulesEvent() panel.Event {
	return panel.Event{Kind: panel.EventDefenseRules, DefenseRules: &nodev1.DefenseRules{
		Bundle: []byte("b"), Signature: []byte("s"), KeyId: "k", PublicKey: []byte("p"),
	}}
}

func newRulesServer(t *testing.T) (*testServer, *rulesKernel) {
	t.Helper()
	k := &rulesKernel{defenseKernel: &defenseKernel{fakeKernel: newFakeKernel()}}
	return newTestServer(t, k, ""), k
}

func TestDefenseRulesAppliedToKernel(t *testing.T) {
	ts, k := newRulesServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	ts.handleEvent(rulesEvent())
	if len(k.got) != 1 {
		t.Fatalf("应应用 1 次，得 %d", len(k.got))
	}
	r := k.got[0]
	if string(r.Bundle) != "b" || string(r.Signature) != "s" || r.KeyID != "k" || string(r.PublicKey) != "p" {
		t.Fatalf("字段没原样交给内核：%+v", r)
	}
	if k.consumer[0] != testServerID {
		t.Fatalf("取数方名应是服务器 id，得 %q", k.consumer[0])
	}
}

func TestDefenseRulesIgnoredWithoutNegotiation(t *testing.T) {
	ts, k := newRulesServer(t)
	welcomeWith(ts)
	ts.handleEvent(rulesEvent())
	if len(k.got) != 0 {
		t.Fatal("没协商 defense_v1 就不该应用规则")
	}
	welcomeWith(ts, panel.FeatureDefense)
	ts.handleEvent(panel.Event{Kind: panel.EventDefenseRules}) // nil 规则
	if len(k.got) != 0 {
		t.Fatal("nil 规则不该应用")
	}
}

// 内核拒收（验签失败、断路器、过期、要快照）只记日志，不崩、不影响后续事件。
func TestDefenseRulesKernelErrorsAreContained(t *testing.T) {
	ts, k := newRulesServer(t)
	welcomeWith(ts, panel.FeatureDefense)
	for _, err := range []error{errors.New("bad sig"), defrules.ErrStale, defrules.ErrNeedSnapshot, &defrules.BreakerError{Hits: 9, Sources: 100}} {
		k.failWith = err
		ts.handleEvent(rulesEvent())
	}
	k.failWith = nil
	ts.handleEvent(rulesEvent())
	if len(k.got) != 1 {
		t.Fatal("拒收之后下一个包仍应正常应用")
	}
}

func TestDefenseRulesWithoutControllerKernel(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	welcomeWith(ts, panel.FeatureDefense)
	ts.handleEvent(rulesEvent())
}

func TestStatsToProtoCarriesRuleFields(t *testing.T) {
	p := statsToProto(core.DefenseStats{AppliedRulesSeq: 1, RulesActive: 2, RulesRejected: 3, BreakerTrips: 4, RuleDrops: 5, WouldRuleDrop: 6, GreyApplied: 7, WouldGrey: 8})
	if p.AppliedRulesSeq != 1 || p.RulesActive != 2 || p.RulesRejected != 3 || p.BreakerTrips != 4 || p.RuleDrops != 5 || p.WouldRuleDrop != 6 || p.GreyApplied != 7 || p.WouldGrey != 8 {
		t.Fatalf("%+v", p)
	}
}

// 断路器拒收的日志只留命中来源的网段（IPv4 /24、IPv6 /48）：这些来源是近期认证成功的用户，完整 IP 不落本机日志。
func TestDefenseRulesBreakerLogMasksSourceIPs(t *testing.T) {
	ts, k := newRulesServer(t)
	var buf bytes.Buffer
	ts.log = slog.New(slog.NewTextHandler(&buf, nil))
	welcomeWith(ts, panel.FeatureDefense)
	k.failWith = fmt.Errorf("rules: %w", &defrules.BreakerError{Hits: 4, Sources: 300, Sample: []netip.Addr{
		netip.MustParseAddr("203.0.113.57"), netip.MustParseAddr("203.0.113.58"), netip.MustParseAddr("2001:db8:12:3456::9"),
	}})
	ts.handleEvent(rulesEvent())
	out := buf.String()
	for _, full := range []string{"203.0.113.57", "203.0.113.58", "2001:db8:12:3456::9", "3456"} {
		if strings.Contains(out, full) {
			t.Fatalf("日志里不该有完整来源 IP %q：%s", full, out)
		}
	}
	for _, want := range []string{"203.0.113.0/24", "2001:db8:12::/48", "命中来源数=4", "近期认证成功的来源数=300"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志应带 %q：%s", want, out)
		}
	}
	if strings.Count(out, "203.0.113.0/24") != 1 {
		t.Fatalf("同一网段只该出现一次：%s", out)
	}
}
