package service

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func alertByTitle(t *testing.T, e *pgEnv, title string) AlertView {
	t.Helper()
	page, err := e.svc.ListAlerts(e.ctx, false, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range page.Items {
		if a.Title == title {
			return a
		}
	}
	t.Fatalf("告警中心里没有 %q", title)
	return AlertView{}
}

// 没配管理员群组时也落告警中心；同一去重键再触发只加次数、刷新内容；换键是新的一条。
func TestAlertCenterRaiseWithoutGroup(t *testing.T) {
	e := newPG(t)
	e.st.tg = settingssvc.Telegram{Enabled: false}
	title := "订阅疑似泄露 " + uuid.NewString()[:8]
	key := "guard-leak:" + uuid.NewString()
	in := DefenseAlert{Key: key, Title: title, Detail: "第一次", Source: AlertSourceSubDefense, Severity: AlertWarn}
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, in); err != nil || ok {
		t.Fatalf("没配群组：ok=%v err=%v", ok, err)
	}
	a := alertByTitle(t, e, title)
	if a.Source != AlertSourceSubDefense || a.Severity != AlertWarn || a.Hits != 1 || a.AckedAt != nil || a.Detail != "第一次" {
		t.Fatalf("首次 %+v", a)
	}
	in.Detail, in.Severity = "第二次", AlertCritical
	if _, err := e.svc.NotifyAdminsDefense(e.ctx, in); err != nil {
		t.Fatal(err)
	}
	b := alertByTitle(t, e, title)
	if b.ID != a.ID || b.Hits != 2 || b.Detail != "第二次" || b.Severity != AlertCritical || b.LastAt.Before(b.FirstAt) {
		t.Fatalf("再触发应同一条加次数：%+v", b)
	}
	// 来源、级别缺省：节点防御、警告
	t2 := "断路器 " + uuid.NewString()[:8]
	if _, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: key + ":2", Title: t2}); err != nil {
		t.Fatal(err)
	}
	if c := alertByTitle(t, e, t2); c.Source != AlertSourceNodeDefense || c.Severity != AlertWarn || c.ID == a.ID {
		t.Fatalf("缺省来源与级别 %+v", c)
	}
	// 来源不认识的拒绝
	if _, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: key + ":3", Title: "x", Source: "nope"}); err == nil {
		t.Fatal("未知来源应报错")
	}
}

// 配了群组：告警中心与投递都写；长标题按字数截断。
func TestAlertCenterRaiseWithGroup(t *testing.T) {
	e := newPG(t)
	chat := int64(-1001234500124)
	e.st.tg = settingssvc.Telegram{Enabled: true, BotUsername: "admin_bot", BotToken: "123:abc", HasToken: true, AdminChatID: &chat}
	base := len(defenseDeliveries(t, e))
	title := "命中突增 " + uuid.NewString()[:8]
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: "surge:" + uuid.NewString(), Title: title, Source: AlertSourceSubDefense}); err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base+1 {
		t.Fatalf("投递 %d → %d", base, n)
	}
	alertByTitle(t, e, title)

	long := strings.Repeat("长", alertTitleMax+10)
	clip := model.AdminAlert{Source: AlertSourceAccess, Severity: AlertInfo, DedupKey: "clip:" + uuid.NewString(), Title: long}
	if err := e.svc.raiseAlert(e.ctx, clip); err != nil {
		t.Fatal(err)
	}
	page, _ := e.svc.ListAlerts(e.ctx, true, 100, 0)
	found := false
	for _, a := range page.Items {
		if r := []rune(a.Title); strings.HasPrefix(a.Title, "长长") && len(r) == alertTitleMax && r[len(r)-1] == '…' {
			found = true
		}
	}
	if !found {
		t.Fatal("长标题应截到上限并以 … 结尾")
	}
}

// 数据巡检没配群组也进告警中心，级别 critical。
func TestAlertCenterIntegrity(t *testing.T) {
	e := newPG(t)
	e.st.tg = settingssvc.Telegram{Enabled: false}
	name := "测试检查 " + uuid.NewString()[:8]
	if ok, err := e.svc.NotifyAdminsIntegrity(e.ctx, IntegrityAlert{Code: "chk_" + uuid.NewString()[:8], Name: name, Count: 3, Since: time.Now()}); err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	a := alertByTitle(t, e, "数据巡检发现异常："+name)
	if a.Source != AlertSourceIntegrity || a.Severity != AlertCritical || !strings.Contains(a.Detail, "3") {
		t.Fatalf("巡检告警 %+v", a)
	}
}

// 确认：一条、全部；重复确认不再写审计；不存在回 404；列表计数与筛选；保留期清理。
func TestAlertCenterAck(t *testing.T) {
	e := newPG(t)
	e.st.tg = settingssvc.Telegram{Enabled: false}
	// 同包别的用例可能留了待处理的（各用例各自回滚，这里稳妥起见先清空）
	if _, err := e.svc.AckAllAlerts(e.ctx); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for i := 0; i < 3; i++ {
		title := "待确认 " + uuid.NewString()[:8]
		titles = append(titles, title)
		if _, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: "ack:" + uuid.NewString(), Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := e.svc.ListAlerts(e.ctx, true, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.Open != 3 || len(page.Items) != 2 {
		t.Fatalf("待处理一页 %+v", page)
	}
	a := alertByTitle(t, e, titles[0])
	auditBase := len(e.audit.events)
	got, err := e.svc.AckAlert(e.ctx, a.ID)
	if err != nil || got.AckedAt == nil {
		t.Fatalf("确认 %+v %v", got, err)
	}
	if len(e.audit.events) != auditBase+1 || e.audit.events[auditBase].Action != alertAuditAcked {
		t.Fatalf("审计 %+v", e.audit.events[auditBase:])
	}
	if _, err := e.svc.AckAlert(e.ctx, a.ID); err != nil || len(e.audit.events) != auditBase+1 {
		t.Fatalf("重复确认应成功且不写审计：%v %d", err, len(e.audit.events))
	}
	if _, err := e.svc.AckAlert(e.ctx, uuid.New()); !isCode(err, errs.NotFound) {
		t.Fatalf("不存在应 404：%v", err)
	}
	all, err := e.svc.ListAlerts(e.ctx, false, 100, 0)
	if err != nil || all.Open != 2 || all.Total < 3 {
		t.Fatalf("全部 %+v %v", all, err)
	}
	n, err := e.svc.AckAllAlerts(e.ctx)
	if err != nil || n != 2 {
		t.Fatalf("全部确认 %d %v", n, err)
	}
	if last := e.audit.events[len(e.audit.events)-1]; last.Action != alertAuditAckedAll || last.Data["count"] != 2 {
		t.Fatalf("全部确认审计 %+v", last)
	}
	auditN := len(e.audit.events)
	if n, err := e.svc.AckAllAlerts(e.ctx); err != nil || n != 0 || len(e.audit.events) != auditN {
		t.Fatalf("没得确认时不写审计：%d %v", n, err)
	}
	// 保留期：截止时间在未来就全删
	if _, err := e.svc.PurgeAlerts(e.ctx, time.Now().Add(time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if all, _ := e.svc.ListAlerts(e.ctx, false, 10, 0); all.Total != 0 {
		t.Fatalf("清理后还剩 %d", all.Total)
	}
}
