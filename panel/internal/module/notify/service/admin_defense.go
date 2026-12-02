package service

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 告警各字段的字数上限：变量进 Telegram 正文，过长截断（detail 里可能有节点名与计数，不会带来源地址以外的业务数据）。
const (
	defenseAlertKeyMax    = 150 // 加上 "defense:" 前缀后不超过去重键的 200
	defenseAlertTitleMax  = 60
	defenseAlertServerMax = 80
	defenseAlertDetailMax = 300
	defenseAlertAdviceMax = 300
)

// DefenseAlert 是 node 的防御评估要发的一条管理员群组告警。Key 在同一次事件里稳定、事件变了就变（含节点启动 id 与累计数），
// 重复评估撞去重键不会重发。
type DefenseAlert struct {
	Key    string
	Title  string // 一句话标题，如「节点拒收了规则包」
	Server string // 涉及的服务器名；整体告警写「全部节点」
	Detail string
	Advice string
	// Trace 是告警中心「溯源」链接的查询串；只进告警中心，不进 Telegram
	Trace string
	// Source 是告警中心里的来源（AlertSource*），空串按节点防御；Severity 是级别（Alert*），空串按警告
	Source   string
	Severity string
}

// NotifyAdminsDefense 记一条告警进告警中心，再给管理员群组排一条群消息（都在调用方事务里，s.tx.Do 加入）。
// 告警中心总是写（去重键相同只加次数）；群消息没有后台开关：adminChat 不可发（Telegram 没开或没配管理员群组）时不写、返回 false，
// 与数据巡检告警同口径。群消息去重键 "defense:<Key>"。返回 true 表示群消息已排进投递（新写的，或撞去重键说明早已排过）。
func (s *Service) NotifyAdminsDefense(ctx context.Context, in DefenseAlert) (bool, error) {
	if in.Key == "" || len(in.Key) > defenseAlertKeyMax || strings.TrimSpace(in.Title) == "" {
		return false, errs.Wrap(errs.Internal, fmt.Errorf("notify: 防御告警参数无效 %q", in.Key))
	}
	alert := model.AdminAlert{
		Source: alertSourceOf(in.Source), Severity: alertSeverityOf(in.Severity), DedupKey: "defense:" + in.Key,
		Title: in.Title, Server: in.Server, Detail: in.Detail, Advice: in.Advice, Trace: traceOf(in.Trace),
	}
	chatID, ok, err := s.adminChat(ctx)
	if err != nil {
		return false, err
	}
	if ok {
		// 「防御告警发 Telegram」开关关着（后台「安全 → 开关」）：只进告警中心；缺行按开
		on, err := s.settings.SwitchEnabled(ctx, settingssvc.SwitchNotifyDefenseTelegram)
		if err != nil {
			return false, err
		}
		ok = on
	}
	if !ok {
		return false, s.tx.Do(ctx, func(ctx context.Context) error { return s.raiseAlert(ctx, alert) })
	}
	notice := adminNotice{
		Code: TemplateAdminDefenseAlert,
		Vars: map[string]string{
			"title":  clipRunes(in.Title, defenseAlertTitleMax),
			"server": clipRunes(in.Server, defenseAlertServerMax),
			"detail": clipRunes(in.Detail, defenseAlertDetailMax),
			"advice": clipRunes(in.Advice, defenseAlertAdviceMax),
		},
		Key: "defense:" + in.Key,
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.raiseAlert(ctx, alert); err != nil {
			return err
		}
		_, err := s.writeAdminNotice(ctx, chatID, notice)
		return err
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// clipRunes 按字数截断（不拆多字节字符）。
func clipRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}
