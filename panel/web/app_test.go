package web

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	scriptTag   = regexp.MustCompile(`(?is)<script\b([^>]*)>`)
	scriptBody  = regexp.MustCompile(`(?is)<script\b([^>]*)>.*?</script>`)
	inlineStyle = regexp.MustCompile(`(?is)<style\b|\sstyle\s*=`)
	assetRef    = regexp.MustCompile(`(?:src|href)="\./([^"]+)"`)
	placeholder = `<meta name="pandora-placeholder" content="unbuilt" />`

	firstScreenScript = regexp.MustCompile(`(?is)<script\b[^>]*\bsrc="\./([^"]+)"`)
	firstScreenLink   = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	linkHref          = regexp.MustCompile(`(?is)\bhref="\./([^"]+)"`)
	linkRel           = regexp.MustCompile(`(?is)\brel\s*=\s*["']([^"']+)["']`)
)

// 首屏预算（未压缩字节）：登录页会下载的 JS / CSS；外框与各页面走懒加载分包，不算在内。
// 2026-10-20 实测后台 JS 383974 / CSS 27853，用户端 JS 423494 / CSS 124375（其中约 95KB 是展示字体的 @font-face）；
// 两边 JS 的大头都是 react-dom、zod、query-core 这层底座。超了先看是不是有模块被静态 import 进了登录路径。
// 2026-12-04 用户端 JS 440000 → 441000：登录页的分段控件加了滑块定位（+745 字节）、首页片段的渐进增强
// （按设备预选下载页签、锚点只滚动不改地址，+576 字节），查过没有新模块进登录路径；实测 440670。
// 2026-12-06 后台 JS 400000 → 401000：弹窗点底部操作时聚焦第一个出错字段（ui/focus-error.ts，+475 字节，
// 登录页的验证码弹窗也用 Modal）。同一轮的长按确认一度把 HoldButton 与令牌表带进首屏（+8KB），已把 ConfirmModal
// 拆到 ui/ConfirmModal.tsx 挡在登录路径外；拆之前基线实测 399950，拆后 400111。
// 2026-12-07 后台 JS 401000 → 410000、用户端 441000 → 451000：引入 motion 的 AnimatePresence / usePresence
// 做退出动效（ui/presence.ts，Modal 与 Toast 都在首屏路径上；两端各 +9.5KB raw、+3.2KB br），xiaobai 看过录屏与
// 体积数字后同意。后台退出时长为 0、不播动画，但 Modal 两端共用，不为后台分一份。实测：后台 409696，用户端 450469。
// 2026-12-07 用户端 JS 451000 → 452000：登录前首屏品牌名回落到入口页里服务端写的站点名（core/site-name.ts，
// 不先闪缺省 pandora）+ 登录 / 注册页 Logo 链到站点落地页（customer/home.ts 的 landingUrl、SiteBrand 的 href），
// 都在登录路径上，共 +594 字节（450469 → 451063）；查过没有新模块进登录路径，只是这几处的小代码。
// 2026-12-08 后台 JS 410000 → 411000：前端报错上报（三个错误边界与全局 error、unhandledrejection 的监听）在首屏路径上，
// 整理与发送拆进按需加载的 shell/crash-send.ts，首屏只留入口（+356 字节，407908 → 408264，连 theme-boot 共 410134）；
// 上报之前后台只剩 222 字节余量。用户端同样 +356，仍在 452000 内。
// 2026-12-10 后台 JS 411000 → 413000、用户端 452000 → 454000：启动哨兵 core/boot-guard.js（整页起不来时上报，
// xiaobai 同意先做），入口页第一个脚本，只写 ES5、不压缩（oxc 压缩会产出新语法），+2120 字节；入口块不变。
// 实测：后台 412559，用户端 453588。
// 2026-12-11 后台 JS 413000 → 413500：哨兵加能力探测（估真实引擎版本，UA 自报的不可信），同时把哨兵写紧，
// 净 +173 字节（2120 → 2293）；后台入口块 12-10 以来自己长了 319 字节（408569 → 408888），余量只剩 122。
// 实测：后台 413051，用户端 453873（仍在 454000 内）。
// 2026-12-12 后台 JS 413500 → 414500、用户端 454000 → 455500：老浏览器打不开时哨兵把白屏换成「浏览器版本太旧」的
// 提示卡（xiaobai 同意），+1127 字节（2293 → 3420，中文文案按 UTF-8 每字 3 字节）；入口块不变。
// 实测：后台 414178，用户端 455000。
var firstScreenBudget = map[string]struct{ js, css int64 }{
	"admin":    {js: 414_500, css: 40_000},
	"customer": {js: 455_500, css: 135_000},
}

func TestEmbeddedAppsHaveEntryForTheirDomain(t *testing.T) {
	for domain, app := range map[string]fs.FS{"admin": AdminApp, "customer": CustomerApp} {
		raw, err := fs.ReadFile(app, "index.html")
		if err != nil {
			t.Fatalf("%s: index.html missing from embed: %v", domain, err)
		}
		index := string(raw)
		if !strings.Contains(index, `<meta name="pandora-app" content="`+domain+`"`) {
			t.Fatalf("%s: entry declares the wrong pandora-app domain", domain)
		}
		if strings.Contains(index, placeholder) {
			t.Logf("%s: placeholder entry embedded; run make frontend-embed to check the real build", domain)
			continue
		}
		checkBuiltEntry(t, domain, app, index)
		// 服务端首页片段插在 <div id="root"> 之前（webapp.insertBeforeRoot）；标记写法一变首页会静默消失
		if domain == "customer" && strings.Count(index, `<div id="root">`) != 1 {
			t.Fatalf("customer: entry must contain exactly one <div id=\"root\"> for the home fragment")
		}
		if domain == "customer" {
			checkImportPage(t, app)
			checkRedeemPage(t, app)
		}
	}
}

// checkBuiltEntry 守三条部署前提：
// webapp 的 CSP 是 script-src 'self' 与 style-src 'self'，入口里任何内联脚本或内联样式都会被浏览器拒绝；
// 入口引用的每个 ./ 资源都必须在 assets/ 下并且真的编进了二进制——webapp 只下发 / 与 /assets/*，
// 引用到根下别的文件，上线后就是 404 白屏。
func checkBuiltEntry(t *testing.T, domain string, app fs.FS, index string) {
	t.Helper()
	for _, tag := range scriptTag.FindAllStringSubmatch(index, -1) {
		if !strings.Contains(tag[1], "src=") {
			t.Fatalf("%s: inline <script> would be blocked by script-src 'self': %s", domain, tag[0])
		}
	}
	if match := inlineStyle.FindString(index); match != "" {
		t.Fatalf("%s: inline style would be blocked by style-src 'self': %q", domain, match)
	}
	refs := assetRef.FindAllStringSubmatch(index, -1)
	if len(refs) == 0 {
		t.Fatalf("%s: built entry references no ./ assets; is vite base still './'?", domain)
	}
	for _, ref := range refs {
		if !strings.HasPrefix(ref[1], "assets/") {
			t.Fatalf("%s: entry references %s outside assets/, which webapp never serves", domain, ref[1])
		}
		if _, err := fs.Stat(app, ref[1]); err != nil {
			t.Fatalf("%s: entry references %s but it is not embedded: %v", domain, ref[1], err)
		}
	}
	if _, err := fs.Stat(app, ".vite"); err == nil {
		t.Fatalf("%s: .vite build metadata must not be embedded", domain)
	}
	// 浏览器控制台转发（frontend/dev/browser-log.ts 的 BROWSER_LOG_MARKER）只在 vite serve 时注入，产物里一个字节都不能有
	err := fs.WalkDir(app, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(app, path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "/@pandora-dev/") {
			t.Errorf("%s: %s contains the dev-only browser log forwarder (/@pandora-dev/)", domain, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("%s: walk embedded app: %v", domain, err)
	}
}

func TestEmbeddedEntryFirstScreenBudget(t *testing.T) {
	for domain, app := range map[string]fs.FS{"admin": AdminApp, "customer": CustomerApp} {
		raw, err := fs.ReadFile(app, "index.html")
		if err != nil {
			t.Fatalf("%s: index.html missing from embed: %v", domain, err)
		}
		index := string(raw)
		if strings.Contains(index, placeholder) {
			t.Logf("%s: placeholder entry embedded; run make frontend-embed to check the real build", domain)
			continue
		}
		js, css, details := sumFirstScreenAssets(t, app, index)
		budget := firstScreenBudget[domain]
		if js <= budget.js && css <= budget.css {
			continue
		}
		t.Fatalf("%s: 首屏体积超预算 — JS %d (预算 %d), CSS %d (预算 %d)\n%s",
			domain, js, budget.js, css, budget.css, strings.Join(details, "\n"))
	}
}

func sumFirstScreenAssets(t *testing.T, app fs.FS, index string) (jsTotal, cssTotal int64, details []string) {
	t.Helper()
	paths := firstScreenAssetPaths(index)
	var jsFiles, cssFiles []string
	for _, p := range paths {
		info, err := fs.Stat(app, p)
		if err != nil {
			t.Fatalf("first-screen asset %s not embedded: %v", p, err)
		}
		size := info.Size()
		switch strings.ToLower(path.Ext(p)) {
		case ".js":
			jsTotal += size
			jsFiles = append(jsFiles, fmt.Sprintf("  %s  %d", p, size))
		case ".css":
			cssTotal += size
			cssFiles = append(cssFiles, fmt.Sprintf("  %s  %d", p, size))
		}
	}
	sort.Strings(jsFiles)
	sort.Strings(cssFiles)
	if len(jsFiles) > 0 {
		details = append(details, fmt.Sprintf("JS 合计 %d:", jsTotal))
		details = append(details, jsFiles...)
	}
	if len(cssFiles) > 0 {
		details = append(details, fmt.Sprintf("CSS 合计 %d:", cssTotal))
		details = append(details, cssFiles...)
	}
	return jsTotal, cssTotal, details
}

func firstScreenAssetPaths(index string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		if seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, m := range firstScreenScript.FindAllStringSubmatch(index, -1) {
		add(m[1])
	}
	for _, tag := range firstScreenLink.FindAllString(index, -1) {
		relM := linkRel.FindStringSubmatch(tag)
		if relM == nil {
			continue
		}
		rel := relM[1]
		if rel != "modulepreload" && rel != "stylesheet" {
			continue
		}
		hrefM := linkHref.FindStringSubmatch(tag)
		if hrefM == nil {
			continue
		}
		add(hrefM[1])
	}
	return out
}

// checkImportPage 守订阅导入页（frontend 的 vite --mode import，subscription/handler/import_page.go 下发）：
// 真产物里必须有它，否则浏览器打开订阅链接只会拿到配置；它在订阅域名上下发、引不到 /assets/，
// 所以每个脚本与样式都内联并带 nonce 占位，数据占位恰好一处，不引任何文件。
func checkImportPage(t *testing.T, app fs.FS) {
	t.Helper()
	raw, err := fs.ReadFile(app, "import.html")
	if err != nil {
		t.Fatalf("customer: import.html missing from the build (npm run build must run vite build --mode import after customer): %v", err)
	}
	page := string(raw)
	if strings.Count(page, "__IMPORT_DATA__") != 1 {
		t.Fatal("customer: import.html must contain exactly one __IMPORT_DATA__ placeholder")
	}
	// 只看真正的标签：内联的脚本正文里可能有 `<script>` 字样（React DOM 的 innerHTML 探测），浏览器把它当脚本文本
	tags := scriptBody.ReplaceAllString(page, "<script$1></script>")
	if strings.Contains(scriptBody.ReplaceAllString(page, ""), "</script") {
		t.Fatal("customer: import.html has a stray </script> outside script bodies")
	}
	for _, m := range scriptTag.FindAllStringSubmatch(tags, -1) {
		if !strings.Contains(m[1], `nonce="__NONCE__"`) && !strings.Contains(m[1], `type="application/json"`) {
			t.Fatalf("customer: import.html script without the nonce placeholder: <script%s>", m[1])
		}
	}
	if regexp.MustCompile(`<style\b[^>]*>`).FindAllString(page, -1) == nil || strings.Contains(page, `<style>`) {
		t.Fatal("customer: import.html styles must be inlined with the nonce placeholder")
	}
	if assetRef.MatchString(page) {
		t.Fatal("customer: import.html must not reference any file")
	}
}

// checkRedeemPage 守礼品卡兑换页（frontend 的 vite --mode redeem，reseller/handler/redeem_page.go 在 /redeem 下发）：
// 兑换站可以是单独的域名、引不到 /assets/，所以同导入页：脚本与样式内联并带 nonce 占位，不引任何文件。
func checkRedeemPage(t *testing.T, app fs.FS) {
	t.Helper()
	raw, err := fs.ReadFile(app, "redeem.html")
	if err != nil {
		t.Fatalf("customer: redeem.html missing from the build (npm run build must run vite build --mode redeem after customer): %v", err)
	}
	page := string(raw)
	tags := scriptBody.ReplaceAllString(page, "<script$1></script>")
	if strings.Contains(scriptBody.ReplaceAllString(page, ""), "</script") {
		t.Fatal("customer: redeem.html has a stray </script> outside script bodies")
	}
	for _, m := range scriptTag.FindAllStringSubmatch(tags, -1) {
		if !strings.Contains(m[1], `nonce="__NONCE__"`) {
			t.Fatalf("customer: redeem.html script without the nonce placeholder: <script%s>", m[1])
		}
	}
	if regexp.MustCompile(`<style\b[^>]*>`).FindAllString(page, -1) == nil || strings.Contains(page, `<style>`) {
		t.Fatal("customer: redeem.html styles must be inlined with the nonce placeholder")
	}
	if assetRef.MatchString(page) {
		t.Fatal("customer: redeem.html must not reference any file")
	}
}
