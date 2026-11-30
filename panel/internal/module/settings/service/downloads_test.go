package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func downloadsService() (*Service, *kvStore, *auditLog) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	return newService(st, fakeTx{}, nil, nil, al), st, al
}

func TestDownloadsDefaultsEmptyNonNil(t *testing.T) {
	s, _, _ := downloadsService()
	d, err := s.Downloads(context.Background())
	if err != nil {
		t.Fatalf("downloads: %v", err)
	}
	if d.Apps == nil || len(d.Apps) != 0 {
		t.Fatalf("defaults: %+v", d)
	}
}

func TestSetDownloadsTrimsAndAuditsWithoutURLs(t *testing.T) {
	s, _, al := downloadsService()
	ctx := context.Background()
	in := []DownloadApp{
		{Platform: " ios ", Name: "  Shadowrocket ", URL: " https://apps.example.test/id1 "},
		{Platform: "windows", Name: "Clash Verge", URL: "https://example.test/dl/clash-verge.exe"},
	}
	if err := s.SetDownloads(ctx, in); err != nil {
		t.Fatalf("set: %v", err)
	}
	d, err := s.Downloads(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	want := []DownloadApp{
		{Platform: "ios", Name: "Shadowrocket", URL: "https://apps.example.test/id1"},
		{Platform: "windows", Name: "Clash Verge", URL: "https://example.test/dl/clash-verge.exe"},
	}
	if len(d.Apps) != 2 || d.Apps[0] != want[0] || d.Apps[1] != want[1] {
		t.Fatalf("stored %+v want %+v", d.Apps, want)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditDownloadsChange || al.entries[0].resourceType != auditResourceSettings {
		t.Fatalf("audit %+v", al.entries)
	}
	b, _ := json.Marshal(al.entries[0].data)
	if strings.Contains(string(b), "https://") {
		t.Fatalf("audit should list names and a digest, not the URLs: %s", b)
	}
	after := al.entries[0].data["after"].(map[string]any)
	if after[keyDownloadsApps+"_count"] != 2 || after[keyDownloadsApps+"_sha256"] != downloadsDigest(want) {
		t.Fatalf("after %v", after)
	}
	labels := after[keyDownloadsApps+"_apps"].([]string)
	if len(labels) != 2 || labels[0] != "ios:Shadowrocket" || labels[1] != "windows:Clash Verge" {
		t.Fatalf("labels %v", labels)
	}
}

func TestSetDownloadsNoopDoesNotWriteOrAudit(t *testing.T) {
	s, _, al := downloadsService()
	ctx := context.Background()
	in := []DownloadApp{{Platform: "android", Name: "Hiddify", URL: "https://example.test/hiddify.apk"}}
	if err := s.SetDownloads(ctx, in); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.SetDownloads(ctx, in); err != nil {
		t.Fatalf("same: %v", err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("noop wrote another audit: %d", len(al.entries))
	}
	// 只改地址不改名称：清单不变，摘要变，仍要写审计
	changed := []DownloadApp{{Platform: "android", Name: "Hiddify", URL: "https://example.test/v2/hiddify.apk"}}
	if err := s.SetDownloads(ctx, changed); err != nil {
		t.Fatalf("url only: %v", err)
	}
	if len(al.entries) != 2 {
		t.Fatalf("url change should audit: %d", len(al.entries))
	}
	before := al.entries[1].data["before"].(map[string]any)
	after := al.entries[1].data["after"].(map[string]any)
	if before[keyDownloadsApps+"_sha256"] == after[keyDownloadsApps+"_sha256"] {
		t.Fatal("digest should differ when only the url changes")
	}
}

func TestSetDownloadsEmptyListClears(t *testing.T) {
	s, _, al := downloadsService()
	ctx := context.Background()
	if err := s.SetDownloads(ctx, []DownloadApp{{Platform: "mac", Name: "Clash Verge", URL: "https://example.test/mac"}}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := s.SetDownloads(ctx, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	d, err := s.Downloads(ctx)
	if err != nil || d.Apps == nil || len(d.Apps) != 0 {
		t.Fatalf("cleared: %+v %v", d, err)
	}
	if len(al.entries) != 2 {
		t.Fatalf("audit %d", len(al.entries))
	}
}

func TestSetDownloadsValidation(t *testing.T) {
	s, _, al := downloadsService()
	ctx := context.Background()
	ok := DownloadApp{Platform: "ios", Name: "Stash", URL: "https://example.test/stash"}
	with := func(f func(a *DownloadApp)) []DownloadApp {
		a := ok
		f(&a)
		return []DownloadApp{a}
	}

	cases := []struct {
		name  string
		apps  []DownloadApp
		field string
		msg   string
	}{
		{"bad platform", with(func(a *DownloadApp) { a.Platform = "linux" }), "apps.0.platform", downloadPlatformMsg},
		{"empty platform", with(func(a *DownloadApp) { a.Platform = "" }), "apps.0.platform", downloadPlatformMsg},
		{"empty name", with(func(a *DownloadApp) { a.Name = "  " }), "apps.0.name", "App 名称必填"},
		{"long name", with(func(a *DownloadApp) { a.Name = strings.Repeat("名", DownloadNameMax+1) }), "apps.0.name", "App 名称最多 40 个字"},
		{"control name", with(func(a *DownloadApp) { a.Name = "a\nb" }), "apps.0.name", "App 名称不能包含换行或控制字符"},
		{"empty url", with(func(a *DownloadApp) { a.URL = "" }), "apps.0.url", "下载地址必填"},
		{"http url", with(func(a *DownloadApp) { a.URL = "http://example.test/x" }), "apps.0.url", "下载地址要以 https:// 开头"},
		{"javascript url", with(func(a *DownloadApp) { a.URL = "javascript:alert(1)" }), "apps.0.url", "下载地址格式不对，要写成 https://… 的完整网址"},
		{"data url", with(func(a *DownloadApp) { a.URL = "data:text/html,hi" }), "apps.0.url", "下载地址格式不对，要写成 https://… 的完整网址"},
		{"no host", with(func(a *DownloadApp) { a.URL = "https:///only-path" }), "apps.0.url", "下载地址格式不对，要写成 https://… 的完整网址"},
		{"userinfo", with(func(a *DownloadApp) { a.URL = "https://user:pass@example.test/x" }), "apps.0.url", "下载地址不能带用户名或密码"},
		{"inner space", with(func(a *DownloadApp) { a.URL = "https://example.test/a b" }), "apps.0.url", "下载地址不能含空格、换行或控制字符"},
		{"newline", with(func(a *DownloadApp) { a.URL = "https://example.test/a\nb" }), "apps.0.url", "下载地址不能含空格、换行或控制字符"},
		{"long url", with(func(a *DownloadApp) { a.URL = "https://example.test/" + strings.Repeat("a", DownloadURLMax) }), "apps.0.url", "下载地址最多 500 个字符"},
		{
			"duplicate same platform ignoring case",
			[]DownloadApp{ok, {Platform: "ios", Name: "STASH", URL: "https://example.test/other"}},
			"apps.1.name", "同一个系统下这个 App 已经有一条了",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertHomeFieldMsg(t, s.SetDownloads(ctx, c.apps), c.field, c.msg)
		})
	}

	many := make([]DownloadApp, DownloadsMax+1)
	for i := range many {
		many[i] = DownloadApp{Platform: "windows", Name: "App" + string(rune('A'+i)), URL: "https://example.test/x"}
	}
	assertHomeFieldMsg(t, s.SetDownloads(ctx, many), "apps", "下载地址最多 24 条")

	// 同名但不同系统是两条合法的下载地址
	both := []DownloadApp{ok, {Platform: "mac", Name: "Stash", URL: "https://example.test/stash-mac"}}
	if err := s.SetDownloads(ctx, both); err != nil {
		t.Fatalf("same name on two platforms: %v", err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("only the valid write should audit: %d", len(al.entries))
	}
}

func TestPublicDownloadsDropsInvalidStoredEntries(t *testing.T) {
	s, st, _ := downloadsService()
	raw, _ := json.Marshal([]DownloadApp{
		{Platform: "ios", Name: "Shadowrocket", URL: "https://example.test/ok"},
		{Platform: "ios", Name: "Evil", URL: "javascript:alert(1)"},
		{Platform: "android", Name: "Plain", URL: "http://example.test/plain"},
		{Platform: "beos", Name: "Odd", URL: "https://example.test/odd"},
		{Platform: "mac", Name: " Spaced ", URL: " https://example.test/spaced "},
	})
	st.kv[keyDownloadsApps] = raw
	d, err := s.PublicDownloads(context.Background())
	if err != nil {
		t.Fatalf("public: %v", err)
	}
	if len(d.Apps) != 2 || d.Apps[0].Name != "Shadowrocket" || d.Apps[1] != (DownloadApp{Platform: "mac", Name: "Spaced", URL: "https://example.test/spaced"}) {
		t.Fatalf("public apps %+v", d.Apps)
	}
	// 后台读口径不过滤，让运营看到并改掉坏数据
	all, err := s.Downloads(context.Background())
	if err != nil || len(all.Apps) != 5 {
		t.Fatalf("admin read should keep every row: %+v %v", all, err)
	}
}

func TestDownloadsCorruptValueIsInternalError(t *testing.T) {
	s, st, _ := downloadsService()
	st.kv[keyDownloadsApps] = json.RawMessage(`{"not":"a list"}`)
	if _, err := s.Downloads(context.Background()); err == nil {
		t.Fatal("corrupt value should be an error")
	}
}

// 用户端首页的「下载 App」一节随首页快照缓存：有改动提交后要通知首页监听方，没变不通知。
func TestSetDownloadsNotifiesHomeListener(t *testing.T) {
	s, _, _ := downloadsService()
	ln := &homeCounter{}
	s.UseHomeChangeListener(ln)
	ctx := context.Background()
	in := []DownloadApp{{Platform: "ios", Name: "Shadowrocket", URL: "https://apps.example.test/id1"}}
	if err := s.SetDownloads(ctx, in); err != nil {
		t.Fatalf("set: %v", err)
	}
	if ln.n != 1 {
		t.Fatalf("home listener after change: %d", ln.n)
	}
	if err := s.SetDownloads(ctx, in); err != nil {
		t.Fatalf("same: %v", err)
	}
	if ln.n != 1 {
		t.Fatalf("noop should not notify: %d", ln.n)
	}
}
