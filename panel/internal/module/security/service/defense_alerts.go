package service

// 节点防御告警（DEF-702；设计见 docs/node-defense/DESIGN.md，处置见运维手册「节点防御告警」一章）。
//
// 评估任务每分钟读一遍节点上报的状态与每小时的事件汇总，把「需要人看」的情况经 notify 排给管理员群组：
//   - 节点拒收了规则包（验签 / 格式 / 条数 / 钉住的公钥不符；断路器拦下的另算）
//   - 断路器触发（一份规则会命中大量近 7 天认证成功的来源，节点整包拒收）
//   - 防御层熄火（累计 panic 过多，节点停止一切防御动作）
//   - 来源事件激增（上一个整点小时的事件数远高于前 24 小时的平均）
// 评估本身没有状态：断路器、拒收、熄火三类各合并成一条，去重键是「类别:UTC 日」，激增是「小时」；同一天里条件持续成立
// （不论多少台节点）只刷新同一条（次数、正文），Telegram 只发第一次。历史：11-21 前按累计数起条，一台节点被拦 2658 次就落了
// 2148 条；11-26 前按「服务器 + 启动 id」起条，一次策略变动让 50 台节点落了 54 条。已确认的当天不会重新打开：确认后同一天
// 新增的节点命中也不再提醒，次日重新计。没配管理员群组时 notify 什么都不写，群组配好后下一轮照常补发（条件仍在的话）。
// 断路器与拒收另要求节点此刻仍卡在旧规则包上（stuckOnOldBundle）：两个计数是节点启动以来的累计数，11-29 前只看计数 > 0，
// 节点早已用上新包仍天天起条。
// 灰名单没有单独告警：它只降级不封禁，数据在后台页（「灰名单 降级 / 本来会降级」）里看。
// 内核层助手的故障目前没有上报字段，评估不到，在运维手册里写明靠 systemd 单元状态自查。

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// 告警阈值。
const (
	// alertFresh：上报超过这么久没更新的节点视为失联，它最后一次的状态不再触发告警（失联由别处提示）。
	alertFresh = 15 * time.Minute
	// surgeMinEvents：上一小时的事件数低于它不算激增。这个绝对下限本身就是「安静面板不报」的保证
	// （前 24 小时平均再低，也要真的收到这么多条才会触发），所以不再另设平均值下限。
	surgeMinEvents = 1000
	// surgeFactor：上一小时的事件数至少是前 24 小时每小时平均值的这么多倍。
	surgeFactor = 10
	// surgeMinHistory：前 24 小时里至少有这么多个有数据的小时才评估激增（刚开始收数据时没有基线）。
	surgeMinHistory = 6
	// alertNamesMax：合并告警的正文里最多列出几台节点的名字，其余写「等 N 台」。
	alertNamesMax = 6
)

// DefenseAlert 是一条待发的防御告警（与 notify 的同名类型字段一一对应，由 app 层适配）。
type DefenseAlert struct {
	Key    string
	Title  string
	Server string
	Detail string
	Advice string
}

// DefenseAlertSender 把告警排给管理员群组；返回 false 表示群组不可发（没配 / 没开），什么都没写。
type DefenseAlertSender interface {
	NotifyAdminsDefense(ctx context.Context, a DefenseAlert) (bool, error)
}

// UseDefenseAlerts 装入告警出口。不装配时 EvaluateDefenseAlerts 什么都不做。
func (s *Service) UseDefenseAlerts(n DefenseAlertSender) { s.alerts = n }

// DefenseAlertResult 是一轮评估的结果：Raised 是此刻成立的告警条件数，Sent 是其中被 notify 接收的条数（含早已排过的）。
type DefenseAlertResult struct{ Raised, Sent int }

// EvaluateDefenseAlerts 跑一轮评估。某一条发送失败不影响其他条，返回第一个错误。
func (s *Service) EvaluateDefenseAlerts(ctx context.Context) (DefenseAlertResult, error) {
	var res DefenseAlertResult
	if s.alerts == nil {
		return res, nil
	}
	now := s.clock().UTC()
	rows, err := s.repo.DefenseServers(ctx)
	if err != nil {
		return res, err
	}
	if rows, err = s.withServerNames(ctx, rows); err != nil {
		return res, err
	}
	hourStart := now.Truncate(time.Hour)
	hours, err := s.repo.DefenseHourlyTotals(ctx, hourStart.Add(-25*time.Hour), hourStart)
	if err != nil {
		return res, err
	}
	var bundle bundleHead
	if bundle.Seq, bundle.IssuedAt, bundle.Known, err = s.repo.DefenseBundleHead(ctx); err != nil {
		return res, err
	}
	alerts := defenseAlerts(bundle, rows, hours, now)
	res.Raised = len(alerts)
	var first error
	for _, a := range alerts {
		sent, err := s.alerts.NotifyAdminsDefense(ctx, a)
		switch {
		case err != nil:
			if first == nil {
				first = err
			}
		case sent:
			res.Sent++
		}
	}
	return res, first
}

// defenseAlerts 是纯函数：由节点状态行与小时汇总得出此刻成立的告警。
// 断路器、拒收（只算此刻仍卡在旧包的节点）、熄火各一条（跨节点合并，顺序按传入的服务器顺序列名字），再加整体激增。
// 只有一台命中时 Server 写它的名字，多台写「N 台节点」并在正文里列名字。
func defenseAlerts(bundle bundleHead, rows []repo.DefenseServerRow, hours []repo.DefenseHourRow, now time.Time) []DefenseAlert {
	var breaker, rejected, tripped []repo.DefenseServerRow
	for _, r := range rows {
		if now.Sub(r.ReportedAt) > alertFresh {
			continue
		}
		stuck := stuckOnOldBundle(r, bundle)
		if stuck && r.BreakerTrips > 0 {
			breaker = append(breaker, r)
		}
		if stuck && r.RulesRejected-r.BreakerTrips > 0 {
			rejected = append(rejected, r)
		}
		if r.Tripped {
			tripped = append(tripped, r)
		}
	}
	day := now.UTC().Format("20060102")
	var out []DefenseAlert
	if len(breaker) > 0 {
		out = append(out, DefenseAlert{
			Key:    "breaker:" + day,
			Title:  "断路器触发，规则包被节点拒收",
			Server: alertServerLabel(breaker),
			Detail: alertDetail(breaker, "拦下了规则包：规则会命中大量近 7 天认证成功的来源，节点整包拒收，仍在用上一份规则",
				func(r repo.DefenseServerRow) int64 { return r.BreakerTrips }, "次"),
			Advice: "到后台「节点防御 › 拦截规则」把刚改过的策略切回「仅观察」或撤销新加的规则，再查是哪一条范围过宽；不要靠关节点上的开关绕过。命中的若是自己的机器，到「安全 › 名单 › 节点豁免」加豁免。",
		})
	}
	if len(rejected) > 0 {
		out = append(out, DefenseAlert{
			Key:    "rejected:" + day,
			Title:  "节点拒收了规则包",
			Server: alertServerLabel(rejected),
			Detail: alertDetail(rejected, "拒收了规则包（验签、格式或条数不对，断路器拦下的不在内）",
				func(r repo.DefenseServerRow) int64 { return r.RulesRejected - r.BreakerTrips }, "次"),
			Advice: "先看节点日志里的拒收原因；多半是节点版本太旧不认识新规则（例如灰名单要先升级节点），或签名密钥换过。必要时先把对应策略切回「关闭」。",
		})
	}
	if len(tripped) > 0 {
		out = append(out, DefenseAlert{
			Key:    "tripped:" + day,
			Title:  "防御层已熄火",
			Server: alertServerLabel(tripped),
			Detail: alertDetail(tripped, "防御层 panic 过多后整层熄火，已停止一切防御动作（连接照常放行，不影响用户）",
				func(r repo.DefenseServerRow) int64 { return r.Panics }, "次 panic"),
			Advice: "到节点日志里找 panic 的堆栈，升级到修复版本后重启节点；在那之前这些机器等于没有防御。",
		})
	}
	if a, ok := surgeAlert(hours, now); ok {
		out = append(out, a)
	}
	return out
}

// alertServerLabel：一台写名字，多台写「N 台节点」。
func alertServerLabel(rows []repo.DefenseServerRow) string {
	if len(rows) == 1 {
		return rows[0].ServerName
	}
	return fmt.Sprintf("%d 台节点", len(rows))
}

// alertDetail 写合并告警的正文：一台时带次数与规则包版本；多台时列前 alertNamesMax 个名字、总次数与单台最多次数。
func alertDetail(rows []repo.DefenseServerRow, what string, count func(repo.DefenseServerRow) int64, unit string) string {
	if len(rows) == 1 {
		r := rows[0]
		return fmt.Sprintf("这台节点累计 %d %s，%s（当前规则包第 %d 版）。", count(r), unit, what, r.RulesSeq)
	}
	var total, peak int64
	names := make([]string, 0, alertNamesMax)
	for i, r := range rows {
		n := count(r)
		total += n
		if n > peak {
			peak = n
		}
		if i < alertNamesMax {
			names = append(names, r.ServerName)
		}
	}
	list := strings.Join(names, "、")
	if len(rows) > alertNamesMax {
		list += fmt.Sprintf(" 等 %d 台", len(rows))
	}
	return fmt.Sprintf("%d 台节点：%s。累计 %d %s，单台最多 %d %s；%s。", len(rows), list, total, unit, peak, unit, what)
}

// surgeAlert 比较上一个整点小时与它之前 24 小时的平均。hours 按小时升序，缺的小时按 0 算平均，但有数据的小时不足 surgeMinHistory 个不评估。
func surgeAlert(hours []repo.DefenseHourRow, now time.Time) (DefenseAlert, bool) {
	last := now.Truncate(time.Hour).Add(-time.Hour)
	var lastEvents, baseSum int64
	history := 0
	for _, h := range hours {
		hs := h.Hour.UTC().Truncate(time.Hour)
		switch {
		case hs.Equal(last):
			lastEvents = h.Events
		case hs.Before(last) && !hs.Before(last.Add(-24*time.Hour)):
			baseSum += h.Events
			history++
		}
	}
	if history < surgeMinHistory || lastEvents < surgeMinEvents {
		return DefenseAlert{}, false
	}
	avg := float64(baseSum) / 24
	if avg > 0 && float64(lastEvents) < avg*surgeFactor {
		return DefenseAlert{}, false
	}
	scale := "前 24 小时几乎没有事件"
	if avg > 0 {
		scale = fmt.Sprintf("前 24 小时每小时平均 %.0f 条的 %.0f 倍", avg, float64(lastEvents)/avg)
	}
	return DefenseAlert{
		Key:    "surge:" + strconv.FormatInt(last.Unix(), 10),
		Title:  "来源事件激增",
		Server: "全部节点",
		Detail: fmt.Sprintf("%s（UTC）这一小时收到 %d 条防御事件，是%s。", last.Format("01-02 15:00"), lastEvents, scale),
		Advice: "到「节点防御 › 总览」看哪些场景和来源在涨：集中在少数来源会被自动处置；大范围扫描可以把对应级别的开关调到「强制执行」。",
	}, true
}
