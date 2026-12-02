package service

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// rulesBackend 在假后端上加规则包（DefenseRulesBackend），序号可在测试中改。
type rulesBackend struct {
	*fakeBackend
	rmu  sync.Mutex
	cur  securitysvc.DefenseBundleInfo
	have bool
	fail bool
}

func (b *rulesBackend) CurrentDefenseBundle(context.Context) (securitysvc.DefenseBundleInfo, bool, error) {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if b.fail {
		return securitysvc.DefenseBundleInfo{}, false, context.DeadlineExceeded
	}
	return b.cur, b.have, nil
}

func (b *rulesBackend) set(seq int64) {
	b.rmu.Lock()
	b.cur = securitysvc.DefenseBundleInfo{Seq: seq, KeyID: "0123456789abcdef", PublicKey: []byte("pub"), Bundle: []byte("bundle"), Signature: []byte("sig")}
	b.have = true
	b.rmu.Unlock()
}

func ruleOutbounds(ss []Outbound) []Outbound {
	var out []Outbound
	for _, o := range ss {
		if o.Kind == OutDefenseRules {
			out = append(out, o)
		}
	}
	return out
}

// 协商了 defense_v1 的会话建流后收到当前规则包；没协商的不收；还没有规则包时不发。
func TestDefenseRulesSentAtOpenOnlyWhenNegotiated(t *testing.T) {
	b := &rulesBackend{fakeBackend: newFakeBackend()}
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()

	none, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	if got := ruleOutbounds(pending(none)); len(got) != 0 {
		t.Fatalf("还没有规则包不该发：%+v", got)
	}

	b.set(5)
	with, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	got := ruleOutbounds(pending(with))
	if len(got) != 1 || got[0].Rules.Seq != 5 || got[0].Rules.KeyID != "0123456789abcdef" || string(got[0].Rules.PublicKey) != "pub" ||
		string(got[0].Rules.Bundle) != "bundle" || string(got[0].Rules.Signature) != "sig" {
		t.Fatalf("应收到完整的规则包：%+v", got)
	}

	without, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta}})
	if err != nil {
		t.Fatal(err)
	}
	if got := ruleOutbounds(pending(without)); len(got) != 0 {
		t.Fatalf("没协商 defense_v1 不该收到规则：%+v", got)
	}
}

// 序号变大的配置轮次里再发一次；序号没变不重复发；只重算名单的轮次不碰规则。
func TestDefenseRulesPushedOnSeqChange(t *testing.T) {
	b := &rulesBackend{fakeBackend: newFakeBackend()}
	b.set(1)
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	s, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	_ = pending(s)

	m.round(ctx, false, true)
	if got := ruleOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("序号没变不该重复发：%+v", got)
	}
	b.set(2)
	m.round(ctx, true, false)
	if got := ruleOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("名单轮次不该发规则：%+v", got)
	}
	m.round(ctx, false, true)
	if got := ruleOutbounds(pending(s)); len(got) != 1 || got[0].Rules.Seq != 2 {
		t.Fatalf("序号变大应发新包：%+v", got)
	}
	b.set(1) // 回退的序号不发（不能让节点退回旧规则）
	m.round(ctx, false, true)
	if got := ruleOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("更小的序号不该发：%+v", got)
	}
}

// 读库失败不影响建流；恢复后下一轮补发。后端不支持规则包时什么都不发。
func TestDefenseRulesReadFailureAndUnsupportedBackend(t *testing.T) {
	b := &rulesBackend{fakeBackend: newFakeBackend(), fail: true}
	b.set(3)
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	s, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatalf("读规则包失败不该让建流失败：%v", err)
	}
	if got := ruleOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("读库失败不该发：%+v", got)
	}
	b.rmu.Lock()
	b.fail = false
	b.rmu.Unlock()
	m.round(ctx, false, true)
	if got := ruleOutbounds(pending(s)); len(got) != 1 {
		t.Fatalf("恢复后下一轮应补发：%+v", got)
	}

	m2 := NewSessionManager(newFakeBackend(), nil, fastOptions())
	s2, err := m2.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	m2.round(ctx, false, true)
	if got := ruleOutbounds(pending(s2)); len(got) != 0 {
		t.Fatalf("后端不支持就不发：%+v", got)
	}
}
