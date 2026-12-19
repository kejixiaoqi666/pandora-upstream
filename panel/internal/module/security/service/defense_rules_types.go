package service

// 面板下发给节点的防御规则：类型与常量（DEF-405/406；设计见 docs/node-defense/DESIGN.md 第 2、4、5 节）。
//
// 规则分两类：
//   - 显式规则（node_defense_rules）：管理员手工建，或决策引擎按画像建。每条带原因、证据、到期时间；
//     L4 临时丢弃最长 24 小时，L5 长期封禁最长 30 天，或永久（只能管理员手工建，xiaobai 12-19 定）。自动只到 L4，L5 必须有人确认。
//     永久只在面板侧：节点包里每条规则仍最长 30 天（defrules.MaxTTL），面板每 6 小时重签时续满；面板停了，节点最多 30 天后放行。
//   - 策略规则（node_defense_policies）：由 ASN 数据编译出来的一大批前缀，现在只有「国内机房」一项，
//     编译时把豁免（自家服务器、人工豁免、最近认证成功的来源）整段切掉。
// 两类合在一起编译成一个签名的规则包整包下发（defense_compile.go）。

import (
	"encoding/json"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 处置级别（与节点端 LevelL4 / LevelL5 一致）。
const (
	DefenseLevelTemp = 4
	DefenseLevelLong = 5
)

// 规则原因编号（规则包里 reason 的低 15 位；只追加，不改号）。
const (
	RuleReasonManual   = 1 // 管理员手工
	RuleReasonScore    = 2 // 画像评分达到「几乎可以确定是扫描 / 爆破」
	RuleReasonPolicyCN = 3 // 策略：国内机房 ASN
	RuleReasonRepeat   = 4 // 重犯升级
)

// 规则来源与状态。
const (
	RuleOriginManual = "manual"
	RuleOriginAuto   = "auto"

	RuleStatusPending = "pending" // 自动提议的 L5，等人确认
	RuleStatusActive  = "active"
	RuleStatusRevoked = "revoked"
	RuleStatusExpired = "expired"
)

// 审计动作（前端 security/audit-actions.ts 的 ACTION_NAMES 要有同名项）。
const (
	ActionDefenseRuleCreate  = "node.defense_rule.create"
	ActionDefenseRuleConfirm = "node.defense_rule.confirm"
	ActionDefenseRuleRevoke  = "node.defense_rule.revoke"
	ActionDefensePolicy      = "node.defense_policy.update"
)

// DefensePermanentExpiry 是永久规则在库里的到期时刻（迁移 00238）：远到不会到，现有「expires_at > now」的查询照常命中。
var DefensePermanentExpiry = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// 容量与时间界限。
const (
	DefenseRuleMax = 2000 // 同时在途（待确认 + 生效）的显式规则上限

	DefenseTempMinTTL  = time.Minute
	DefenseTempMaxTTL  = 24 * time.Hour
	DefenseLongMinTTL  = time.Hour
	DefenseLongMaxTTL  = 30 * 24 * time.Hour
	defenseProposalTTL = 7 * 24 * time.Hour // 自动提议的 L5 没人确认，这么久之后作废
	defenseRuleNoteMax = 200

	// 手工规则的前缀宽度下限（与迁移里的检查一致）：规则是针对来源的，宽网段只能走策略。
	ruleV4MinBits = 16
	ruleV6MinBits = 32
)

// requireDefenseReason 规整人工写操作的原因（确认 / 驳回 / 撤销 / 豁免的增删）：选填、最多 200 字。
// 11-10 后台重做第三批起原因改选填（用户定）：写了就进审计的 reason，没写审计只记动作与对象。
// action 留着给调用方说明是哪个操作，提示文案现在不区分。
func requireDefenseReason(action, note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		return "", errs.Invalid(map[string]string{"note": "原因最多 200 字"})
	}
	return note, nil
}

// RuleEvidence 是一条规则的依据：自动规则带画像里的证据，手工规则带备注。
type RuleEvidence struct {
	Code   string `json:"code"`
	Points int    `json:"points,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// DefenseRule 是一条显式规则。
type DefenseRule struct {
	ID          int64
	Prefix      netip.Prefix
	Level       int
	Reason      int
	Origin      string
	Status      string
	Note        string
	Evidence    []RuleEvidence
	Strikes     int
	TTL         time.Duration
	Permanent   bool // 永久（只有 L5）：ExpiresAt 是 DefensePermanentExpiry，TTL 记 L5 上限
	CreatedBy   *uuid.UUID
	CreatedAt   time.Time
	ExpiresAt   time.Time
	ActivatedAt *time.Time
	ConfirmedBy *uuid.UUID
	ConfirmedAt *time.Time
	RevokedAt   *time.Time
}

func ruleFromRow(r repo.DefenseRuleRow) (DefenseRule, bool) {
	p, err := netip.ParsePrefix(r.Prefix)
	if err != nil {
		return DefenseRule{}, false
	}
	out := DefenseRule{
		ID: r.ID, Prefix: p, Level: int(r.Level), Reason: int(r.Reason), Origin: r.Origin, Status: r.Status, Note: r.Note,
		Strikes: int(r.Strikes), TTL: time.Duration(r.TTLSeconds) * time.Second, Permanent: r.Permanent, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(), ConfirmedBy: r.ConfirmedBy,
	}
	if json.Unmarshal([]byte(r.Evidence), &out.Evidence) != nil {
		out.Evidence = nil
	}
	if r.ActivatedAt != nil {
		t := r.ActivatedAt.UTC()
		out.ActivatedAt = &t
	}
	if r.ConfirmedAt != nil {
		t := r.ConfirmedAt.UTC()
		out.ConfirmedAt = &t
	}
	if r.RevokedAt != nil {
		t := r.RevokedAt.UTC()
		out.RevokedAt = &t
	}
	return out, true
}

func evidenceJSON(ev []RuleEvidence) string {
	if len(ev) == 0 {
		return "[]"
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ttlBounds 返回某级别允许的 TTL 范围。
func ttlBounds(level int) (lo, hi time.Duration) {
	if level == DefenseLevelLong {
		return DefenseLongMinTTL, DefenseLongMaxTTL
	}
	return DefenseTempMinTTL, DefenseTempMaxTTL
}
