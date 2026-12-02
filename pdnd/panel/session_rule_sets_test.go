package panel

import (
	"slices"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

// Hello 带上本机已有的规则集摘要；面板下发的 RuleSets 原样交给编排层。
func TestSessionRuleSets(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	have := []string{"aa", "bb"}
	s, _, _ := newSessionFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.RuleSets = func() []string { return have }
	})
	st := fc.takeStream(t, 5*time.Second)
	_ = st.SendWelcome(1, 1)
	nextEvent(t, s, EventWelcome)
	if got := fc.firstHello(0).GetRuleSetSha256(); !slices.Equal(got, have) {
		t.Fatalf("Hello 的规则集摘要 = %v", got)
	}
	msg := &nodev1.RuleSets{Sets: []*nodev1.RuleSet{{Sha256: "cc", Content: []byte(`{}`)}}}
	_ = st.Send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_RuleSets{RuleSets: msg}})
	ev := nextEvent(t, s, EventRuleSets)
	if !proto.Equal(ev.RuleSets, msg) {
		t.Fatal("EventRuleSets 与下发不一致")
	}
	st.end()
}
