package kernel

// 只有测试在用的防御层帮手：生产代码没有「运行时移除面板」与「读进程级计数」的路径
// （面板集合改了要重启进程），所以这些留在测试里，不进发布二进制（守卫 .github/scripts/deadcode.sh）。

import (
	"net"
	"net/netip"
)

// ForgetPanelDefense 去掉 consumer 的设置，生效配置回到本机基线与其余面板。
func ForgetPanelDefense(consumer string) {
	defenseMu.Lock()
	defer defenseMu.Unlock()
	delete(panelDefenses, consumer)
	recomputeDefenseLocked()
}

// ForgetPanelRules 去掉 consumer 的规则：它下发的丢弃立刻不再生效。
func ForgetPanelRules(consumer string) {
	ruleMu.Lock()
	defer ruleMu.Unlock()
	delete(panelRuleSets, consumer)
	publishRuleTablesLocked()
}

// forget 取消一个取数方的登记。
func (a *defenseAgg) forget(consumer string) {
	a.mu.Lock()
	delete(a.consumers, consumer)
	a.n.Store(int32(len(a.consumers)))
	a.mu.Unlock()
}

// GreyStats 是灰名单命中的累计：真的抬了分数的次数与只观察时「本来会抬」的次数。
type GreyStats struct{ Applied, Observed uint64 }

// GreyStatsNow 读灰名单命中计数。
func GreyStatsNow() GreyStats { return GreyStats{greyApplied.Load(), wouldGrey.Load()} }

func (s Scenario) String() string {
	if int(s) < len(scenarioNames) {
		return scenarioNames[s]
	}
	return "invalid"
}

// ScenarioCounts 返回自进程启动以来各场景的信号总数，下标是 Scenario。
func ScenarioCounts() [numScenarios]int64 {
	var out [numScenarios]int64
	for i := range scenarioCounts {
		out[i] = scenarioCounts[i].Load()
	}
	return out
}

// reset 清掉熄火状态与全部来源状态。
func (g *sourceGuard) reset() {
	g.tripped.Store(false)
	g.panics.Store(0)
	for i := range g.shards {
		s := &g.shards[i]
		s.mu.Lock()
		s.entries = make(map[netip.Addr]*sourceEntry)
		s.mu.Unlock()
	}
}

// noteFail 是一个权重为 1 的通用失败信号。
func (g *sourceGuard) noteFail(addr net.Addr) { g.signal(addr, ScenarioTLSGarbage, "") }
