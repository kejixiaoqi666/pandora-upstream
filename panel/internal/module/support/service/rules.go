package service

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// categories 是允许的工单分类（封闭枚举：分类用于路由、统计与 SLA，自由文本会让这三样失效）；
// 按用户遇到的问题分五类，用户端建单必选（用户 11-12 定，迁移 00145）。顺序即用户端选项的顺序。
var categories = []Category{
	{Code: "connect", Name: "连不上"},
	{Code: "slow", Name: "速度慢"},
	{Code: "billing", Name: "支付"},
	{Code: "traffic", Name: "流量"},
	{Code: "other", Name: "其他"},
}

// Categories 返回工单分类（固定顺序）。
func (s *Service) Categories() []Category {
	out := make([]Category, len(categories))
	copy(out, categories)
	return out
}

func validCategory(code string) bool {
	for _, c := range categories {
		if c.Code == code {
			return true
		}
	}
	return false
}

// 文本长度上限（按字符数）。
const (
	subjectMin = 4
	subjectMax = 120
	createMin  = 10
	bodyMax    = 5000
	reasonMax  = 500
	macroTitle = 20
)

// slaHours 按优先级给出「首次响应 / 解决」的小时数；必须保持首次响应 < 解决时限。
var slaHours = map[string][2]int{
	PriorityUrgent: {1, 8},
	PriorityHigh:   {4, 24},
	PriorityNormal: {12, 72},
	PriorityLow:    {24, 168},
}

// slaDue 按优先级算首次响应与解决的截止时间（未知优先级按 normal）。
func slaDue(priority string, from time.Time) (first, resolution time.Time) {
	h, ok := slaHours[priority]
	if !ok {
		h = slaHours[PriorityNormal]
	}
	return from.Add(time.Duration(h[0]) * time.Hour), from.Add(time.Duration(h[1]) * time.Hour)
}

// priorityFor 由分类推导优先级：用户不能自选（谁都会选 urgent），客服可以事后调整。
func priorityFor(category string) string {
	if category == "billing" {
		return PriorityHigh
	}
	return PriorityNormal
}

// escalatedPriority 是人工升级后的优先级：至少 high，已是 urgent 不降。
func escalatedPriority(p string) string {
	if p == PriorityLow || p == PriorityNormal {
		return PriorityHigh
	}
	return p
}

// newTicketNo 生成工单号：TK + UTC 日期 + 8 位 base32（40 位随机）。
func newTicketNo(now time.Time) (string, error) {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
	return fmt.Sprintf("TK%s-%s", now.UTC().Format("20060102"), enc), nil
}

// subjectFromBody 从正文首个非空行生成标题：按字符截到 120，太短的加固定前缀以满足最短 4 字。
func subjectFromBody(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if len(runes) > subjectMax {
			runes = runes[:subjectMax]
		}
		subject := string(runes)
		if utf8.RuneCountInString(subject) < subjectMin {
			subject = "用户咨询：" + subject
		}
		return subject
	}
	return ""
}

// normalizeCreate 去空白后校验建单输入（标题为空时取正文首行；分类必选）；不合法回 422（字段级）。
func normalizeCreate(in *CreateInput) error {
	in.Subject = strings.TrimSpace(in.Subject)
	in.Category = strings.TrimSpace(in.Category)
	in.Body = strings.TrimSpace(in.Body)
	if in.Subject == "" {
		in.Subject = subjectFromBody(in.Body)
	}
	fields := map[string]string{}
	if n := utf8.RuneCountInString(in.Subject); n < subjectMin || n > subjectMax || hasNUL(in.Subject) {
		fields["subject"] = "标题需在 4–120 字之间"
	}
	if n := utf8.RuneCountInString(in.Body); n < createMin || n > bodyMax || hasNUL(in.Body) {
		fields["body"] = "内容需在 10–5000 字之间"
	}
	switch {
	case in.Category == "":
		fields["category"] = "请选择问题类型"
	case !validCategory(in.Category):
		fields["category"] = "无效的分类"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

// ValidateCreate 只校验建单输入本身（标题、正文、分类、图片张数），不碰库、不改 in：
// handler 在占建单限流名额之前调，输入不合法的请求不占名额；Create 里照样再校验一遍。
// 要查库的检查（订单归属、图片是否有效、未结工单上限）在 Create 里，排在占名额之后。
func ValidateCreate(in CreateInput) error {
	if err := normalizeCreate(&in); err != nil {
		return err
	}
	_, err := normalizeAttachmentIDs(in.AttachmentIDs)
	return err
}

// normalizeBody 去空白后校验回复正文（1–5000 字、不含 NUL）。
func normalizeBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(body); n < 1 || n > bodyMax || hasNUL(body) {
		return "", errs.Invalid(map[string]string{"body": "内容需在 1–5000 字之间"})
	}
	return body, nil
}

// normalizeReason 去空白后校验撤回说明、改状态原因（可空、≤500 字、不含 NUL）；field 是出错时的字段名。
func normalizeReason(field, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > reasonMax || hasNUL(reason) {
		return "", errs.Invalid(map[string]string{field: "不能超过 500 字"})
	}
	return reason, nil
}

// normalizeMacro 去空白后校验快捷回复（标题 1–20 字、正文 1–5000 字、都不含 NUL）。
func normalizeMacro(in MacroInput) (MacroInput, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	fields := map[string]string{}
	if n := utf8.RuneCountInString(in.Title); n < 1 || n > macroTitle || hasNUL(in.Title) {
		fields["title"] = "标题必须为 1 到 20 个字"
	}
	if n := utf8.RuneCountInString(in.Body); n < 1 || n > bodyMax || hasNUL(in.Body) {
		fields["body"] = "内容必须为 1 到 5000 个字"
	}
	if len(fields) > 0 {
		return in, errs.Invalid(fields)
	}
	return in, nil
}

// hasNUL 报告文本里有没有 NUL（PG 的 text 不收，放进库会变成 500）。
func hasNUL(s string) bool { return strings.IndexByte(s, 0) >= 0 }

// transitions 是工单状态的转换表。用户侧动作另有限制（已解决后不能再关闭或撤回），在各方法里判断；
// 已解决的工单用户回复、客服回复或手动改状态都会重新打开。
var transitions = map[string][]string{
	StatusOpen:     {StatusOpen, StatusResolved},
	StatusResolved: {StatusOpen, StatusResolved},
}

// CanTransition 报告工单能否从 from 转到 to。
func CanTransition(from, to string) bool {
	for _, t := range transitions[from] {
		if t == to {
			return true
		}
	}
	return false
}

// agentSettable 是客服能直接设置的：已解决、重新打开（未解决），以及升级动作（StatusActionEscalate，状态落在未解决）。
var agentSettable = map[string]bool{
	StatusResolved: true, StatusOpen: true, StatusActionEscalate: true,
}

// agentTargetStatus 把客服请求的状态（含升级动作）换成真正写库的状态。
func agentTargetStatus(to string) string {
	if to == StatusActionEscalate {
		return StatusOpen
	}
	return to
}

// agentStatusCols 算客服把工单从 from 改成 to（可为升级动作）时要写的列：
//   - 已解决：resolved_at、closed_at 保留已有、没有则 now；closed_reason 原本已解决时保留原因，否则 agent_closed；closed_note 已解决 → 已解决时保留
//   - 未解决（含升级）：resolved_at、closed_at、closed_reason、closed_note 一律清空（重新打开）
//   - 升级：escalated_at 保留已有、没有则 now，优先级至少 high；其它不动 escalated_at
func agentStatusCols(from, to string, resolvedAt, closedAt, escalatedAt *time.Time, closedReason, closedNote *string,
	priority string, now time.Time) map[string]any {
	cols := map[string]any{"status": agentTargetStatus(to)}
	if to == StatusResolved {
		cols["resolved_at"] = keepOr(resolvedAt, now)
		cols["closed_at"] = keepOr(closedAt, now)
		reason := ClosedByAgent
		if from == StatusResolved && closedReason != nil {
			reason = *closedReason
		}
		cols["closed_reason"] = reason
		if from == StatusResolved {
			cols["closed_note"] = closedNote
		} else {
			cols["closed_note"] = nil
		}
	} else {
		cols["resolved_at"] = nil
		cols["closed_at"] = nil
		cols["closed_reason"] = nil
		cols["closed_note"] = nil
	}
	if to == StatusActionEscalate {
		cols["escalated_at"] = keepOr(escalatedAt, now)
		cols["priority"] = escalatedPriority(priority)
	}
	return cols
}

// keepOr 返回已有时间，没有时返回 now。
func keepOr(t *time.Time, now time.Time) time.Time {
	if t != nil {
		return *t
	}
	return now
}

// normalizeReplyBody 是用户与客服回复的正文校验：带图时可以不写字（存空串，迁移 00136、00138 放开了这一种），其余同 normalizeBody。
func normalizeReplyBody(body string, hasImages bool) (string, error) {
	if hasImages && strings.TrimSpace(body) == "" {
		return "", nil
	}
	return normalizeBody(body)
}

// withImageNote 给管理员提醒的正文补上「[图片 N 张]」（提醒不转发图片本身）。
func withImageNote(body string, images int) string {
	if images == 0 {
		return body
	}
	note := fmt.Sprintf("[图片 %d 张]", images)
	if body == "" {
		return note
	}
	return body + "\n" + note
}
