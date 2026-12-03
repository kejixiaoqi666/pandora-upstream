package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

func setupItem(t *testing.T, c SetupChecklist, key string) SetupItem {
	t.Helper()
	for _, it := range c.Items {
		if it.Key == key {
			return it
		}
	}
	t.Fatalf("清单里没有 %s", key)
	return SetupItem{}
}

func TestSetupChecklistFreshInstall(t *testing.T) {
	e := newTestEnv()
	c, err := e.svc.SetupChecklist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Items) != 10 {
		t.Fatalf("应有 10 项，实际 %d", len(c.Items))
	}
	for _, key := range []string{"site_name", "payment", "plan", "node", "mail", "site_url", "sub_domain", "backup", "telegram", "captcha"} {
		if st := setupItem(t, c, key).State; st != SetupTodo {
			t.Errorf("%s 全新安装应是 todo，实际 %s", key, st)
		}
	}
	// 默认站点名也算没做；可选项不计入总数
	if c.Done != 0 || c.Total != 6 {
		t.Fatalf("Done/Total = %d/%d，期望 0/6", c.Done, c.Total)
	}
	for _, it := range c.Items {
		if it.Level == SetupRequired && it.Hint == "" {
			t.Errorf("%s 没做时要写清为什么", it.Key)
		}
	}
}

func TestSetupChecklistAllDone(t *testing.T) {
	e := newTestEnv()
	dir := t.TempDir()
	for _, n := range []string{"a.dump.age", "a.dump.age.sha256", "a.dump.age.seal"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.opt.BackupDir = dir
	e.ports.setup = setupFakes{
		siteName: "星河", siteURL: "https://example.test", mailOK: true, captcha: "turnstile", plans: 2, domains: 1,
		telegram:  settingssvc.Telegram{Enabled: true, HasToken: true},
		providers: []paymentsvc.ProviderView{{Adapter: "epay", Enabled: true, AcceptingNew: true, HasCredentials: true}},
	}
	e.ports.nodeCounts = nodesvc.ReportNodeCounts{Total: 3, Online: 3}
	c, err := e.svc.SetupChecklist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range c.Items {
		// 备份项依赖真实目录与异地配置文件，这里只核对其余项
		if it.Key != "backup" && it.State != SetupDone {
			t.Errorf("%s 应是 done，实际 %s（%s）", it.Key, it.State, it.Hint)
		}
	}
}

func TestSetupChecklistOfflineChannelDoesNotCount(t *testing.T) {
	e := newTestEnv()
	// 线下收款是系统自带、人工记账用的渠道：只有它时用户仍然没法自己付款
	e.ports.setup.providers = []paymentsvc.ProviderView{{Adapter: paymentsvc.AdapterOffline, Enabled: true, AcceptingNew: false, HasCredentials: false}}
	c, _ := e.svc.SetupChecklist(context.Background())
	if st := setupItem(t, c, "payment").State; st != SetupTodo {
		t.Errorf("只有线下渠道应是 todo，实际 %s", st)
	}
	e.ports.setup.providers = append(e.ports.setup.providers, paymentsvc.ProviderView{Adapter: "epay", Enabled: true, AcceptingNew: true, HasCredentials: true})
	c, _ = e.svc.SetupChecklist(context.Background())
	if st := setupItem(t, c, "payment").State; st != SetupDone {
		t.Errorf("有一个能收新单的在线渠道应是 done，实际 %s", st)
	}
}

func TestSetupChecklistPaymentAndNodeNuances(t *testing.T) {
	e := newTestEnv()
	e.ports.setup.providers = []paymentsvc.ProviderView{
		{Adapter: "epay", Enabled: true, AcceptingNew: false, HasCredentials: true},
		{Adapter: "epay", Enabled: false, AcceptingNew: true, HasCredentials: true},
	}
	e.ports.nodeCounts = nodesvc.ReportNodeCounts{Total: 2, Online: 0}
	c, _ := e.svc.SetupChecklist(context.Background())
	if st := setupItem(t, c, "payment").State; st != SetupWarn {
		t.Errorf("启用了但不能收新订单应是 warn，实际 %s", st)
	}
	if st := setupItem(t, c, "node").State; st != SetupWarn {
		t.Errorf("有节点但全离线应是 warn，实际 %s", st)
	}
}

func TestSetupChecklistOneFailureDoesNotSinkTheList(t *testing.T) {
	e := newTestEnv()
	e.ports.errFor["ListProviders"] = errBoom
	e.ports.errFor["Telegram"] = errBoom
	c, err := e.svc.SetupChecklist(context.Background())
	if err != nil {
		t.Fatalf("单项读失败不该让整份清单失败：%v", err)
	}
	if st := setupItem(t, c, "payment").State; st != SetupUnknown {
		t.Errorf("payment 应是 unknown，实际 %s", st)
	}
	if st := setupItem(t, c, "telegram").State; st != SetupUnknown {
		t.Errorf("telegram 应是 unknown，实际 %s", st)
	}
	if st := setupItem(t, c, "mail").State; st != SetupTodo {
		t.Errorf("没出错的项照常判断，mail 应是 todo，实际 %s", st)
	}
}

func TestSetupChecklistUnreadableBackupDirIsNotReportedAsMissing(t *testing.T) {
	e := newTestEnv()
	e.svc.opt.BackupDir = filepath.Join(t.TempDir(), "nope")
	c, _ := e.svc.SetupChecklist(context.Background())
	if st := setupItem(t, c, "backup").State; st != SetupUnknown {
		t.Errorf("面板读不到目录不代表没备份，应是 unknown，实际 %s", st)
	}
}
