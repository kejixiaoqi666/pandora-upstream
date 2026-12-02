package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

// defenseSettingsBackend 在假后端上加防御开关（DefenseSettingsBackend），revision 可在测试中改。
type defenseSettingsBackend struct {
	*fakeBackend
	dmu  sync.Mutex
	cur  securitysvc.DefenseSettings
	fail bool
}

func (b *defenseSettingsBackend) DefenseSettings(context.Context) (securitysvc.DefenseSettings, error) {
	b.dmu.Lock()
	defer b.dmu.Unlock()
	if b.fail {
		return securitysvc.DefenseSettings{}, context.DeadlineExceeded
	}
	return b.cur, nil
}

func (b *defenseSettingsBackend) set(s securitysvc.DefenseSettings) {
	b.dmu.Lock()
	b.cur = s
	b.dmu.Unlock()
}

func newDefenseSettingsBackend() *defenseSettingsBackend {
	return &defenseSettingsBackend{fakeBackend: newFakeBackend(), cur: securitysvc.DefenseSettings{
		Mode: "enforce", Level2: "enforce", Level3: "monitor", Level4: "monitor", Level5: "monitor", Revision: 1,
	}}
}

func defenseOutbounds(ss []Outbound) []Outbound {
	var out []Outbound
	for _, o := range ss {
		if o.Kind == OutDefenseSettings {
			out = append(out, o)
		}
	}
	return out
}

// 协商了 defense_v1 的会话建流后收到一次当前开关；没协商的不收。
func TestDefenseSettingsSentAtOpenOnlyWhenNegotiated(t *testing.T) {
	b := newDefenseSettingsBackend()
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()

	with, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta, FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	got := defenseOutbounds(pending(with))
	if len(got) != 1 || got[0].Defense.Revision != 1 || got[0].Defense.Level3 != "monitor" || got[0].Defense.Mode != "enforce" {
		t.Fatalf("协商了 defense_v1 应收到一次当前开关：%+v", got)
	}

	without, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta}})
	if err != nil {
		t.Fatal(err)
	}
	if got := defenseOutbounds(pending(without)); len(got) != 0 {
		t.Fatalf("没协商 defense_v1 不该收到开关：%+v", got)
	}
}

// 开关改了（修订号变大）之后的配置轮次里，在线会话再收到一次；修订号没变不重复发。
func TestDefenseSettingsPushedOnRevisionChange(t *testing.T) {
	b := newDefenseSettingsBackend()
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	id := uuid.New()
	s, err := m.Open(ctx, id, Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	_ = pending(s) // 建流时那一次

	m.round(ctx, false, true)
	if got := defenseOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("修订号没变不该重复发：%+v", got)
	}

	b.set(securitysvc.DefenseSettings{Mode: "monitor", Level2: "off", Level3: "enforce", Level4: "monitor", Level5: "monitor", Revision: 2})
	m.round(ctx, false, true)
	got := defenseOutbounds(pending(s))
	if len(got) != 1 || got[0].Defense.Revision != 2 || got[0].Defense.Mode != "monitor" || got[0].Defense.Level2 != "off" {
		t.Fatalf("修订号变大应发新开关：%+v", got)
	}

	m.round(ctx, true, false) // 只重算名单的轮次不碰开关
	if got := defenseOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("名单轮次不该发开关：%+v", got)
	}
}

// 读库失败：不下发、不影响建流和配置名单；恢复后下一轮补发。
func TestDefenseSettingsReadFailureDoesNotBreakSession(t *testing.T) {
	b := newDefenseSettingsBackend()
	b.fail = true
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	s, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatalf("读开关失败不该让建流失败：%v", err)
	}
	if got := defenseOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("读库失败不该发：%+v", got)
	}
	b.dmu.Lock()
	b.fail = false
	b.dmu.Unlock()
	m.round(ctx, false, true)
	if got := defenseOutbounds(pending(s)); len(got) != 1 {
		t.Fatalf("恢复后下一轮应补发：%+v", got)
	}
}

// 后端没实现 DefenseSettingsBackend（旧替身 / 精简装配）：什么都不发，不崩。
func TestDefenseSettingsWithoutBackendSupport(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	s, err := m.Open(context.Background(), uuid.New(), Hello{Features: []string{FeatureDefenseV1}})
	if err != nil {
		t.Fatal(err)
	}
	m.round(context.Background(), false, true)
	if got := defenseOutbounds(pending(s)); len(got) != 0 {
		t.Fatalf("后端不支持就不发：%+v", got)
	}
	_ = time.Second
}
