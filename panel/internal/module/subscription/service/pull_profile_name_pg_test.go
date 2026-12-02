package service

// 拉取响应里的配置名（Content-Disposition 的文件名）：默认「站点名 · 套餐名」，有备注只显示备注，清空备注回到默认。

import (
	"net/url"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

func TestPullProfileNameDefaultNoteCleared(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	var planName string
	if err := de.env.row(ctx, `SELECT p.name FROM plans p JOIN subscriptions s ON s.plan_id = p.id WHERE s.id = ?`, sub.ID).Scan(&planName); err != nil {
		t.Fatal(err)
	}
	site, err := de.svc.settings.Site(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 套餐名缓存 30 秒；三次拉取同一套餐，名字不变，缓存命中不影响结果
	check := func(step, want string) {
		t.Helper()
		res, err := pull(de, ctx, token, testPrefix)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if wantCD := render.ContentDisposition(want); res.ContentDisposition != wantCD {
			t.Fatalf("%s: Content-Disposition\n got  %s\n want %s", step, res.ContentDisposition, wantCD)
		}
		_, after, _ := strings.Cut(res.ContentDisposition, "filename*=UTF-8''")
		if got, _ := url.PathUnescape(after); got != want {
			t.Fatalf("%s: 解码后 %q want %q", step, got, want)
		}
	}
	check("默认", site.Name+render.ProfileNameSeparator+planName)
	de.exec(t, ctx, `UPDATE subscriptions SET label = ? WHERE id = ?`, "妈妈的 iPad", sub.ID)
	check("填了备注", "妈妈的 iPad")
	de.exec(t, ctx, `UPDATE subscriptions SET label = NULL WHERE id = ?`, sub.ID)
	check("清空备注", site.Name+render.ProfileNameSeparator+planName)
}
