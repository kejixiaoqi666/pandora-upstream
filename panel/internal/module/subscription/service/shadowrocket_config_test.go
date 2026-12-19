package service

import (
	"errors"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

func TestShadowrocketConfigURL(t *testing.T) {
	for _, raw := range []string{"", "http://example.test/sub/demo", "https://example.test/%GG"} {
		if shadowrocketConfigURL(raw) != "" {
			t.Fatal("不可用链接不应生成配置入口")
		}
	}
	want := "https://example.test/sub/demo.conf?lang=zh&target=shadowrocket-config"
	for _, raw := range []string{want, "https://example.test/sub/demo?target=uri&lang=zh"} {
		if shadowrocketConfigURL(raw) != want {
			t.Fatal("刷新地址未保留订阅参数或重复追加扩展名")
		}
	}
}

func TestShadowrocketConfigPull(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	useCoverNodes(de)
	de.settings.setGuard(settingssvc.ImportGuardFirst, 5)
	if _, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatal(err)
	}
	v, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if v.Link == "" || v.ShadowrocketConfigLink != v.Link+".conf?target=shadowrocket-config" {
		t.Fatal("导入页缺少独立配置链接")
	}
	req := PullRequest{Prefix: testPrefix, Token: token + ".conf", Target: "shadowrocket-config"}
	res, err := de.svc.Pull(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	body := string(res.Body)
	if !strings.Contains(res.ContentDisposition, ".conf") || !strings.Contains(body, "#!MANAGED-CONFIG "+v.ShadowrocketConfigLink+" ") || !strings.Contains(body, "cdn.example.org = server:https://") || strings.Contains(body, "other.example.org") || strings.Contains(body, "203.0.113.10") {
		t.Fatal("配置文件名、刷新链接或专用解析错误")
	}
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrImportClosed) {
		t.Fatal("首次导入保护未生效")
	}
	if _, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatal(err)
	}
	again, err := de.svc.Pull(ctx, req)
	if err != nil || again.ETag != res.ETag {
		t.Fatal("重新开放后配置更新失败或摘要不稳定")
	}
}
