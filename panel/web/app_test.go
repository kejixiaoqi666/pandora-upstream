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
// 2026-12-24 用户端 455500 → 456000：注册来源（十倍路径「先量再动」，xiaobai 同意开工）。记录与读取放进按需加载的
// customer/landing.ts，首屏只留落地时同步抓查询串与来路、两处按需加载的入口，+469 字节；12-12 以来别的改动已用掉
// 大半余量（实测 455204，只剩 296）。实测：用户端 455673。
// 2026-12-24 用户端 456000 → 456500：召回邮件里「没续原因」的落地页（十倍路径「续费那一下」第 3 项）要在登录前判地址，
// 页面本身按需加载（customer/reason/），首屏只留地址常量（reason/path.ts）与一处懒加载入口，+379 字节；
// 先前直接 import 页面时首屏是 503748。实测：用户端 456052。
// 2026-12-24 设计系统换成全站 Tailwind + shadcn（xiaobai 当天要求去掉「不引组件库」并重构设计系统）：
//   - 后台 CSS 40000 → 90000。Tailwind 的工具类是每端一份全局样式、在首屏就下载，以后每重做一页、每装一个 shadcn 组件都会长
//     （旧的 CSS Modules 跟着页面分包走，首屏 CSS 只随登录页变）。所以 CSS 这一栏从贴身的预算改成防失控的上限：拦字体被内联、
//     整份 preflight 或另一端的页面样式混进来这类事。实测后台 31473 → 55766（gzip 约 7.0KB → 11.9KB），多出来的是
//     Tailwind 的 @property 与层声明约 6KB、shadcn 组件要的那部分重置约 3KB、button / card / badge 三个组件约 13.4KB、
//     旧浏览器用的重置兜底约 1.3KB。两端各扫各的页面（admin/tailwind.css、customer/home.css），互不带对方页面的类。
//     用户端 57347 → 73759，仍在 135000 内。
//   - 后台 JS 414500 → 415000：Base UI 的 CSPProvider 包在两端的根上（关掉它运行时注入 <style>，入口 CSP 是 style-src 'self'），
//     +275 字节，去掉它正好回到 414238。实测：后台 414513，用户端 456361（仍在 456500 内）。
//   - 用户端 JS 456500 → 476500：页面开始用 motion 的动效组件（xiaobai 当天要求「在适当的位置加上动效」；选购页的页签滑块、
//     卡片进场、价格换档）。页面只用轻量的 m.*（motion/react-m），动画引擎 domMax 由外框交给 LazyMotion
//     （lib/motion-features.ts，约 105KB，在登录后才下载的外框分包里，不在首屏）。入口仍多 19802 字节（451095 → 470897，gzip 138.9KB → 145.9KB）：
//     motion 15 把 setFeatureDefinitions（首屏的 AnimatePresence 要调）和 VisualElement 类写在 motion-dom 的同一个模块文件里，
//     全站只要有一处用到动效组件，这个类连同它引的 MotionValue、帧调度就跟着那个模块留在入口包，打包器拆不开一个模块。
//     直接用 motion.*（不经 LazyMotion）时入口是同一个数、引擎还要挤进页面分包，所以用 LazyMotion。后台还没用动效组件，不受影响。
//     实测：用户端 476187。
//
// 2026-12-25 后台 JS 415000 → 415500：哨兵在入口页自己的脚本没拿到时先自动整页刷新一次（core/boot-guard.js 的 renew）。
// 浏览器后退、恢复标签页会用缓存里的旧入口页来要已被新版本换掉的文件，原来是白屏加一条「启动失败」；12-25 生产上出过一条。
// 哨兵不压缩，+506 字节（3420 → 3926）；入口块不变。实测：后台 415208，用户端 470272（仍在 476500 内）。
//
// 2026-12-28 后台 JS 415500 → 416000：弹窗点遮罩关闭改成按下和松开都在遮罩上才算（ui/useModalDialog.ts 的
// useBackdropDismiss），在弹窗里拖选文字拖到外面松手不再关掉弹窗、丢掉没保存的内容。登录前的常驻弹窗用 Modal，
// 这段在入口块里，压缩后已无可省；没有新模块进登录路径。实测：后台 415626。
var firstScreenBudget = map[string]struct{ js, css int64 }{
	"admin":    {js: 416_000, css: 90_000},
	"customer": {js: 476_500, css: 135_000},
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
			checkSinglePage(t, app, "import.html", "import", "__IMPORT_DATA__")
			checkSinglePage(t, app, "redeem.html", "redeem", "")
			checkSinglePage(t, app, "shop.html", "shop", "")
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

// checkSinglePage 守订阅域名上下发的三个单页：订阅导入页（vite --mode import，subscription/handler/import_page.go 下发）、
// 分销礼品卡兑换页（vite --mode redeem）与分销商分站页（vite --mode shop，二者由 reseller/handler/redeem_page.go 下发）。真产物里必须有它们，否则浏览器打开订阅链接
// 只会拿到配置、GET /redeem 与 GET /shop 回 404；它们引不到 /assets/，所以每个脚本与样式都内联并带 nonce 占位，不引任何文件；
// dataMark 非空时数据占位恰好一处。
func checkSinglePage(t *testing.T, app fs.FS, name, mode, dataMark string) {
	t.Helper()
	raw, err := fs.ReadFile(app, name)
	if err != nil {
		t.Fatalf("customer: %s missing from the build (npm run build must run vite build --mode %s after customer): %v", name, mode, err)
	}
	page := string(raw)
	if dataMark != "" && strings.Count(page, dataMark) != 1 {
		t.Fatalf("customer: %s must contain exactly one %s placeholder", name, dataMark)
	}
	// 只看真正的标签：内联的脚本正文里可能有 `<script>` 字样（React DOM 的 innerHTML 探测），浏览器把它当脚本文本
	tags := scriptBody.ReplaceAllString(page, "<script$1></script>")
	if strings.Contains(scriptBody.ReplaceAllString(page, ""), "</script") {
		t.Fatal("customer: " + name + " has a stray </script> outside script bodies")
	}
	for _, m := range scriptTag.FindAllStringSubmatch(tags, -1) {
		if !strings.Contains(m[1], `nonce="__NONCE__"`) && !strings.Contains(m[1], `type="application/json"`) {
			t.Fatalf("customer: %s script without the nonce placeholder: <script%s>", name, m[1])
		}
	}
	if regexp.MustCompile(`<style\b[^>]*>`).FindAllString(page, -1) == nil || strings.Contains(page, `<style>`) {
		t.Fatalf("customer: %s styles must be inlined with the nonce placeholder", name)
	}
	if assetRef.MatchString(page) {
		t.Fatalf("customer: %s must not reference any file", name)
	}
}
