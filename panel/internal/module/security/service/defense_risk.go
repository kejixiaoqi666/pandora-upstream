package service

// 「封国内机房」手动开启的风险等级（2026-11-13 起可以手动开，按层级升级危险预警程度；2026-11-21 去掉 7 天自动豁免，
// 原来的 2 级「注意」随之取消，等级数值 1、3、4 保持不变，前端按数值对应）：
// 原来误判回放门禁没过就不许切到 enforce；现在任何时候都能开，但要按风险等级确认，服务端同样校验：
//   1 可以启用  门禁全过（观察满 30 天，会被封的来源都已处理）——直接开
//   3 警告      观察不满 30 天——确认等级 + 必须写原因
//   4 危险      有会被封的来源还没登记豁免也没标成自己的机器——确认等级 + 必须写原因 + 输入「确认开启」
// 「会被封」只算策略真封的（policyBlocks：把握高的国内云厂商）；把握中、低的不在封禁范围里，不推高等级
// （11-14 用户「按推荐改」：原来把把握中的也算进 3 级，抬高了等级）。标成「自己的机器」的算处理过（defense_own.go）。

import (
	"strconv"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// RiskLevel 是手动开启「封国内机房」的风险等级。
type RiskLevel int

const (
	RiskOK      RiskLevel = 1
	RiskWarning RiskLevel = 3
	RiskDanger  RiskLevel = 4

	// RiskDangerConfirmText 是危险等级下要手输的确认语。
	RiskDangerConfirmText = "确认开启"
)

var riskNames = map[RiskLevel]string{RiskOK: "可以启用", RiskWarning: "警告", RiskDanger: "危险"}

// riskOf 由回放报告算风险等级，取命中的最高一级。
func riskOf(rep ReplayReport) RiskLevel {
	switch {
	case rep.HighUncovered > 0:
		return RiskDanger
	case rep.ObservedSince == nil || rep.ObservedDays < DefenseReplayMinDays:
		return RiskWarning
	default:
		return RiskOK
	}
}

// EnforceAck 是切到 enforce 时管理员对风险的确认：Level 是页面上看到的等级（与服务端现算的不一致就要重新确认），
// ConfirmText 只在危险等级要（RiskDangerConfirmText）。
type EnforceAck struct {
	Level       RiskLevel
	ConfirmText string
}

// checkEnforceAck 按风险等级核对确认；不通过回 409（等级变了）或 422（缺原因、缺确认语）。
func checkEnforceAck(level RiskLevel, ack EnforceAck, note string) error {
	if level <= RiskOK {
		return nil
	}
	if ack.Level != level {
		return errs.Newf(errs.Conflict, "现在的风险等级是 "+strconv.Itoa(int(level))+" 级（"+riskNames[level]+"），请按这个等级重新确认")
	}
	fields := map[string]string{}
	if level >= RiskWarning && strings.TrimSpace(note) == "" {
		fields["note"] = "风险等级为警告及以上，必须写开启原因"
	}
	if level == RiskDanger && strings.TrimSpace(ack.ConfirmText) != RiskDangerConfirmText {
		fields["confirm_text"] = "请输入「" + RiskDangerConfirmText + "」"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}
