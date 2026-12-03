package defprofile

import (
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 决策（DEF-405）：把画像结果、来源的网络性质和这个来源过去的处置记录，决定成「不处置 / 自动 L4 / 提议 L5」。
// 纯函数，不碰库和时钟；落库、豁免、人工确认在 node service 的 defense_decide.go。
//
// 规则（每一条都有测试，改阈值要改测试）：
//   - 评分达到「几乎可以确定是扫描 / 爆破」（severe）才自动处置，且最多到 L4；
//   - 共享出口类网络（固网运营商、移动、教育网）不自动处置：同一个地址后面可能是成千上万个真用户，只留给人看；
//   - L4 的有效期按这个来源 30 天内被封的次数升级：第 1 次 10 分钟，第 2 次 1 小时，之后 24 小时；
//   - 已经被封过 3 次以上又来的，除了照常封 24 小时，再提议 L5（长期封禁）——提议要有人确认才生效。

// 自动处置的参数。
const (
	AutoBand = BandSevere
	// ProposeAfter 是触发 L5 提议的历史封禁次数：已经封过这么多次又被判为 severe。
	ProposeAfter = 3
	// ProposalTTL 是 L5 提议默认的有效期（人确认时可以改）。
	ProposalTTL = 7 * 24 * time.Hour
)

var tempLadder = [...]time.Duration{10 * time.Minute, time.Hour, 24 * time.Hour}

// Candidate 是决策的输入。PriorStrikes 是这个来源最近 30 天内被封的次数。
type Candidate struct {
	Result       Result
	Kind         ipintel.Kind
	PriorStrikes int
}

// Action 是决策结果。
type Action string

const (
	ActionNone  Action = ""
	ActionBlock Action = "block" // 自动 L4（Propose 为真时另外提议 L5，等人确认）
)

// Decision 是一个来源的决策。Why 在 Action 为空时说明为什么不处置（给日志和测试看）。
type Decision struct {
	Action  Action
	Level   int
	TTL     time.Duration
	Strikes int // 这次处置之后的累计次数
	// Propose 为真表示除了 L4 之外，再提议一条 L5（有效期 ProposalTTL，需要人确认）。
	Propose bool
	Why     string
}

// 不处置的原因。
const (
	WhyBelowBand   = "below_band"
	WhySharedExit  = "shared_exit"
	WhyPrivate     = "private"
	WhyUnclassable = ""
)

// autoKind 说明哪些网络性质允许自动处置。
func autoKind(k ipintel.Kind) bool {
	switch k {
	case ipintel.KindDatacenter, ipintel.KindScanner, ipintel.KindUnknown:
		return true
	}
	return false
}

// Decide 给一个来源做决策。
func Decide(c Candidate) Decision {
	if c.Result.Band != AutoBand {
		return Decision{Why: WhyBelowBand}
	}
	if c.Kind == ipintel.KindPrivate {
		return Decision{Why: WhyPrivate}
	}
	if !autoKind(c.Kind) {
		return Decision{Why: WhySharedExit}
	}
	strikes := max(c.PriorStrikes, 0)
	return Decision{Action: ActionBlock, Level: 4, TTL: tempLadder[min(strikes, len(tempLadder)-1)], Strikes: strikes + 1, Propose: strikes >= ProposeAfter}
}
