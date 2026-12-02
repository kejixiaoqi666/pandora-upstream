package render

import "testing"

// 配置名：有备注名只显示备注名；没起备注名是「站点名 · 套餐名」；套餐名取不到只有站点名；站点名空时用默认站点名。
func TestProfileName(t *testing.T) {
	for _, tc := range []struct{ site, label, plan, want string }{
		{"示例云", "", "月付基础版", "示例云 · 月付基础版"},
		{"示例云", "妈妈的 iPad", "月付基础版", "妈妈的 iPad"},
		{"示例云", "  ", "月付基础版", "示例云 · 月付基础版"},
		{"示例云", "", "", "示例云"},
		{"示例云", "", "  ", "示例云"},
		{"", "", "Pro", "Pandora · Pro"},
		{"", "", "", "Pandora"},
		{"", "Home", "Pro", "Home"},
	} {
		if got := ProfileName(tc.site, tc.label, tc.plan); got != tc.want {
			t.Errorf("ProfileName(%q, %q, %q) = %q, want %q", tc.site, tc.label, tc.plan, got, tc.want)
		}
	}
	// 进 Content-Disposition 时 ASCII 回退名不留双空格，UTF-8 原名完整
	got := ContentDisposition(ProfileName("Pandora", "", "Pro Plan"))
	want := `attachment; filename="Pandora Pro Plan"; filename*=UTF-8''Pandora%20%C2%B7%20Pro%20Plan`
	if got != want {
		t.Fatalf("ContentDisposition(profile)\n got  %s\n want %s", got, want)
	}
	// 只有备注名时
	got = ContentDisposition(ProfileName("Pandora", "Mom iPad", "Pro Plan"))
	want = `attachment; filename="Mom iPad"; filename*=UTF-8''Mom%20iPad`
	if got != want {
		t.Fatalf("ContentDisposition(label)\n got  %s\n want %s", got, want)
	}
}
