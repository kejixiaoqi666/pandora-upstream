package kernel

// 面板后台设的防御开关（docs/node-defense/DESIGN.md I5）。
//
// 生效配置 = 本机配置（defense.json）与各面板设置合并：
//   - 总开关取本机总开关与所有面板总开关里最小的：本机写 off 就是 off，写 monitor 就最多是 monitor，面板只能往下收；
//     本机没写 mode 时不设上限，但没有任何面板给过设置之前总开关是 off（缺省关，由面板打开）；
//   - 各级状态：没有任何面板给过设置时用本机文件里的基线；有了就以面板为准，多个面板（一个进程接多个面板）取最小。
//     同样受上面总开关的限制（effective 取总开关与该级较小者）。
// 面板的设置只在内存里：节点重启后到下一次建流收到 Welcome 之后的设置前，用本机基线（本机没写 mode 就是 off）。
// 表与队列的上限（max_sources 等）只看本机文件，面板不能改。

import (
	"fmt"
	"sync"
)

// PanelDefense 是一个面板的开关设置。
type PanelDefense struct {
	Revision uint64
	Master   DefenseMode
	Levels   [6]DefenseMode
}

var (
	defenseMu     sync.Mutex
	localDefense  DefenseConfig
	panelDefenses = map[string]PanelDefense{}
)

// ParsePanelDefense 把面板下发的四个字符串校验成 PanelDefense：任何一个不是 off / monitor / enforce 就整份拒绝。
func ParsePanelDefense(revision uint64, mode, l2, l3, l4, l5 string) (PanelDefense, error) {
	p := PanelDefense{Revision: revision}
	var err error
	if p.Master, err = parseDefenseMode(mode); err != nil {
		return PanelDefense{}, fmt.Errorf("panel defense: %w", err)
	}
	for _, it := range []struct {
		level int
		v     string
	}{{LevelL2, l2}, {LevelL3, l3}, {LevelL4, l4}, {LevelL5, l5}} {
		if p.Levels[it.level], err = parseDefenseMode(it.v); err != nil {
			return PanelDefense{}, fmt.Errorf("panel defense: level L%d: %w", it.level, err)
		}
	}
	return p, nil
}

// SetPanelDefense 记下 consumer（面板）的设置并重算生效配置。修订号比已记下的小的忽略（乱序到达的旧设置）。
func SetPanelDefense(consumer string, p PanelDefense) {
	defenseMu.Lock()
	defer defenseMu.Unlock()
	if old, ok := panelDefenses[consumer]; ok && old.Revision > p.Revision {
		return
	}
	panelDefenses[consumer] = p
	recomputeDefenseLocked()
}

// panelDefenseRevision 返回 consumer 已应用的设置修订号；没有为 0。
func panelDefenseRevision(consumer string) uint64 {
	defenseMu.Lock()
	defer defenseMu.Unlock()
	return panelDefenses[consumer].Revision
}

// recomputeDefenseLocked 合并本机配置与各面板设置并原子发布。调用方持有 defenseMu。
func recomputeDefenseLocked() {
	merged := localDefense
	if len(panelDefenses) == 0 {
		if merged.MasterUnset {
			merged.Master = DefenseOff
		}
	} else {
		first := true
		var levels [6]DefenseMode
		for _, p := range panelDefenses {
			if p.Master < merged.Master {
				merged.Master = p.Master
			}
			for l := LevelL2; l <= LevelL5; l++ {
				if first || p.Levels[l] < levels[l] {
					levels[l] = p.Levels[l]
				}
			}
			first = false
		}
		for l := LevelL2; l <= LevelL5; l++ {
			merged.Levels[l] = levels[l]
		}
	}
	activeDefenseConfig.Store(&merged)
}

// effectiveLevelsString 是 stats 里给面板看的各级实际生效状态，形如 "L2=enforce,L3=monitor,L4=monitor,L5=monitor"。
func effectiveLevelsString(c *DefenseConfig) string {
	return fmt.Sprintf("L2=%s,L3=%s,L4=%s,L5=%s",
		c.effective(LevelL2), c.effective(LevelL3), c.effective(LevelL4), c.effective(LevelL5))
}
