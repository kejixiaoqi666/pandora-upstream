package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

func defenseDeliveries(t *testing.T, e *pgEnv) []model.Delivery {
	t.Helper()
	var out []model.Delivery
	if err := e.scan(e.ctx, &out, `SELECT * FROM notification_deliveries WHERE template_code = ? ORDER BY id`, TemplateAdminDefenseAlert); err != nil {
		t.Fatal(err)
	}
	return out
}

// 防御告警：字段进投递、去重键不关某个用户、同一次事件只排一次、换一次事件是新的一条；没配群组时什么都不写。
func TestNotifyAdminsDefense(t *testing.T) {
	e := newPG(t)
	adminChatID := int64(-1001234500088)
	e.st.tg = settingssvc.Telegram{Enabled: true, BotUsername: "admin_bot", BotToken: "123:abc", HasToken: true, AdminChatID: &adminChatID}
	base := len(defenseDeliveries(t, e))
	key := "breaker:" + uuid.NewString() + ":2"
	in := DefenseAlert{
		Key: key, Title: "断路器触发，规则包被节点拒收", Server: "hk-1",
		Detail: "这台节点累计 2 次拦下了规则包。", Advice: "把策略切回仅观察。",
	}
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, in); err != nil || !ok {
		t.Fatalf("首次告警 ok=%v err=%v", ok, err)
	}
	ds := defenseDeliveries(t, e)
	if len(ds) != base+1 {
		t.Fatalf("应新增 1 条，实际 %d → %d", base, len(ds))
	}
	d := ds[len(ds)-1]
	if d.Channel != ChannelTelegram || d.Status != model.StatusQueued || d.UserID != nil {
		t.Fatalf("投递形状不对 %+v", d)
	}
	p := noticeOpenPayload(t, e, d)
	if p.To != "-1001234500088" || p.Vars["title"] != in.Title || p.Vars["server"] != "hk-1" || p.Vars["detail"] != in.Detail ||
		p.Vars["advice"] != in.Advice || len(p.Vars) != 4 {
		t.Fatalf("payload %+v", p)
	}
	// 同一事件再排：撞去重键，不写新的，但仍回 true
	if n := len(defenseDeliveries(t, e)); n != base+1 {
		t.Fatalf("首次告警应正好一条，实际 %d", n)
	}
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, in); err != nil || !ok {
		t.Fatalf("重复告警 ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base+1 {
		t.Fatalf("重复告警不该再写，实际 %d 条", n)
	}
	// 累计数变了是新的一次
	in.Key = key + "9"
	in.Detail = "累计 29 次。"
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, in); err != nil || !ok {
		t.Fatalf("新的一次 ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base+2 {
		t.Fatalf("新的一次应再写一条，实际 %d 条", n)
	}
	// 变量按字数截断，不拆多字节字符；空标题拒绝
	long := DefenseAlert{Key: key + "long", Title: "标题", Detail: strings.Repeat("宽", defenseAlertDetailMax+50)}
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, long); err != nil || !ok {
		t.Fatalf("长正文 ok=%v err=%v", ok, err)
	}
	last := defenseDeliveries(t, e)
	if n := len(last); n != base+3 {
		t.Fatalf("长正文应写一条，实际 %d", n)
	}
	p = noticeOpenPayload(t, e, last[len(last)-1])
	if got := []rune(p.Vars["detail"]); len(got) != defenseAlertDetailMax || got[len(got)-1] != '…' {
		t.Fatalf("截断后 %d 个字符，末字符 %q", len(got), string(got[len(got)-1]))
	}
	for _, bad := range []DefenseAlert{{}, {Key: "k"}, {Key: strings.Repeat("k", defenseAlertKeyMax+1), Title: "x"}} {
		if ok, err := e.svc.NotifyAdminsDefense(e.ctx, bad); err == nil || ok {
			t.Fatalf("无效告警 %+v 应当报错：ok=%v err=%v", bad, ok, err)
		}
	}
	// 去重键带 defense: 前缀
	var n int64
	if err := e.scan(e.ctx, &n, `SELECT count(*) FROM notification_events WHERE dedupe_key = ?`, "defense:"+key); err != nil || n != 1 {
		t.Fatalf("去重键应带 defense: 前缀：%d %v", n, err)
	}
	if err := e.scan(e.ctx, &n, `SELECT count(*) FROM notification_events WHERE dedupe_key = ?`, key); err != nil || n != 0 {
		t.Fatalf("不该用不带前缀的键：%d %v", n, err)
	}
	// 标题、节点名、建议都按字数截断（正文已在上面验过）
	clipped := DefenseAlert{
		Key: key + "clip", Title: strings.Repeat("题", defenseAlertTitleMax+5), Server: strings.Repeat("服", defenseAlertServerMax+5),
		Detail: "细节", Advice: strings.Repeat("议", defenseAlertAdviceMax+5),
	}
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, clipped); err != nil || !ok {
		t.Fatalf("长字段 ok=%v err=%v", ok, err)
	}
	all := defenseDeliveries(t, e)
	p = noticeOpenPayload(t, e, all[len(all)-1])
	for name, c := range map[string]struct {
		got string
		max int
	}{
		"title": {p.Vars["title"], defenseAlertTitleMax}, "server": {p.Vars["server"], defenseAlertServerMax}, "advice": {p.Vars["advice"], defenseAlertAdviceMax},
	} {
		if r := []rune(c.got); len(r) != c.max || r[len(r)-1] != '…' {
			t.Errorf("%s 截到 %d 个字符（上限 %d），末字符 %q", name, len(r), c.max, string(r[len(r)-1]))
		}
	}
	// 键正好 150 字可以
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: strings.Repeat("q", defenseAlertKeyMax), Title: "x"}); err != nil || !ok {
		t.Fatalf("150 字的键应接受：ok=%v err=%v", ok, err)
	}
}

func TestNotifyAdminsDefenseNoGroup(t *testing.T) {
	e := newPG(t)
	e.st.tg = settingssvc.Telegram{Enabled: false}
	base := len(defenseDeliveries(t, e))
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: "tripped:x", Title: "防御层熄火"}); err != nil || ok {
		t.Fatalf("没配群组应什么都不写：ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base {
		t.Fatalf("不该写投递：%d → %d", base, n)
	}
}

// 「防御告警发 Telegram」开关关着：群组配好了也不写投递，但告警中心照写；开回来后新告警照常发。
func TestNotifyAdminsDefenseSwitchOff(t *testing.T) {
	e := newPG(t)
	adminChatID := int64(-1001234500088)
	e.st.tg = settingssvc.Telegram{Enabled: true, BotUsername: "admin_bot", BotToken: "123:abc", HasToken: true, AdminChatID: &adminChatID}
	e.st.defenseTgOff = true
	base := len(defenseDeliveries(t, e))
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: "breaker:sw:" + uuid.NewString(), Title: "开关关着"}); err != nil || ok {
		t.Fatalf("开关关着应只进告警中心：ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base {
		t.Fatalf("不该写投递：%d → %d", base, n)
	}
	e.st.defenseTgOff = false
	if ok, err := e.svc.NotifyAdminsDefense(e.ctx, DefenseAlert{Key: "breaker:sw:" + uuid.NewString(), Title: "开关开着"}); err != nil || !ok {
		t.Fatalf("开关开着应照常发：ok=%v err=%v", ok, err)
	}
	if n := len(defenseDeliveries(t, e)); n != base+1 {
		t.Fatalf("应新增 1 条：%d → %d", base, n)
	}
}

// clipRunes 的边界。
func TestClipRunes(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"  abc  ", 10, "abc"},
		{"abc", 3, "abc"},
		{"abcd", 3, "ab…"},
		{"宽宽宽宽", 2, "宽…"},
		{"", 5, ""},
	} {
		if got := clipRunes(c.in, c.max); got != c.want {
			t.Errorf("clipRunes(%q,%d)=%q want %q", c.in, c.max, got, c.want)
		}
	}
}
