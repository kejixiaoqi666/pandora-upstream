package webapp

// 首页片段的模板与视图：整页用 Tailwind 类名（home.css 只扫描本文件生成样式），区块照 Shadcnblocks
// （首屏 hero33、规模 stats1、卖点 feature26、套餐 pricing31、常见问题 faq7、页脚 footer2），亮点照 21st（Border Beam、Dot Matrix），
// 讲述顺序参考 Mobbin 上的 ExpressVPN、Surfshark：首屏 → 规模 → 卖点 → 套餐 → 覆盖地区 → 下载 App → 常见问题 → 收尾 → 页脚。
// 片段里不能有脚本与内联样式：展开收起只用 <details>，设备页签是 radio + label（home.css 按 :checked 显隐），
// 条长是 CSS 类（地区条按节点数占最大值的比例在这里算好档位类名）。Tailwind 只认源码里完整出现的类名，不要拼接类名。
// 少数元素另带一个 ph- 开头的钩子类（ph-title-end、ph-more、ph-qa、ph-rec、ph-cc、ph-offer、ph-pc-name、ph-cta-note 等），没有样式，给测试与 home.ts 认元素用。
// 首屏右栏是装饰用的产品卡（aria-hidden），文字信息都在左栏。
// 收尾区固定用深底白字（不跟 primary 走：深色主题下 primary 是浅色，收尾区会变成浅底），深色主题下加一圈细边与页面底色分开。

import (
	"bytes"
	"html/template"
	"slices"
	"strconv"
	"strings"
)

const (
	// homeFeaturedPlans 是首页直接露出的套餐张数，其余收进「查看全部」。
	homeFeaturedPlans = 3
	// homeMaxPlatforms 是设备页签的上限（home.css 按位置写了这么多个页签的显隐规则）。
	homeMaxPlatforms = 6
	// homeStageApps 是首屏产品卡里列几个 App。
	homeStageApps = 3
)

// homePlatform 是下载 App 页签里一种系统的写死文案：Name 对上装配处给的 HomeApp.Platform（app 层 customer_home_extras.go 的 homePlatformNames），
// Key 给 home.ts 按 UA 预选页签用，Tab 是页签上的字，Where 是 App 名下的一行说明。页签按这张表的顺序排，表外的系统排在最后。
type homePlatform struct {
	Name, Key, Tab, Where string
}

var homePlatforms = []homePlatform{
	{Name: "iPhone / iPad", Key: "ios", Tab: "iPhone", Where: "App Store · 需要非中国大陆的 Apple ID"},
	{Name: "安卓", Key: "android", Tab: "Android", Where: "下载 apk 安装"},
	{Name: "Windows", Key: "win", Tab: "Windows", Where: "下载 .exe 安装"},
	{Name: "Mac", Key: "mac", Tab: "Mac", Where: "按芯片选 Apple 或 Intel 版"},
}

type homeView struct {
	SiteName  string
	Title     string
	TitleEnd  string // 标题末尾的句号（。．.！!）单拆出来，和站点名后的圆点同色；h1 的文字不变
	CanSignup bool
	Invite    bool
	JoinHref  string // 套餐卡与「看全部套餐」去哪：能注册去注册页，否则去登录页
	Intro     []string
	Featured  []homePlanView
	More      []homePlanView
	PlanTotal int
	FAQ       []homeFAQView
	Regions   []homeRegionView
	NodeTotal int
	AppGroups []homeAppGroup
	Offer     *homePlanView // 首屏的价格面板：排在最前的那张套餐（有推荐时是推荐的）；没有套餐为 nil
	Stage     homeStage
}

type homePlanView struct {
	HomePlan
	Cur, Amt, Per string   // 主价签拆成币符、金额、单位（「¥12.00 / 月」→「¥」「12.00」「/ 月」），拆不开时整串在 Amt
	Facts         []string // 用量按「 · 」拆成一条条
}

type homeFAQView struct {
	Q string
	A []string
}

type homeRegionView struct {
	HomeRegion
	Bar string // 长度条的档位类名 ph-w-1 … ph-w-10
}

type homeAppGroup struct {
	Key, Tab, Platform, Where string
	Main                      HomeApp   // 主推：同一系统里后台排在第一个的
	Others                    []HomeApp // 同系统的其余 App
}

// homeStage 是首屏右栏装饰卡里的字：套餐名、用量取第一张套餐，App 名取下载 App 的前几个。
type homeStage struct {
	Eyebrow  string
	PlanName string
	Usage    string
	Timed    bool // 按时间的套餐才出「还剩 N 天」
	Apps     []homeStageApp
}

type homeStageApp struct {
	Name, Platform string
}

const homeHTML = `<div id="ph-home" class="min-h-screen overflow-x-clip bg-background text-foreground">
  <header class="sticky top-0 z-30 border-b border-border/60 bg-background/80 backdrop-blur-md">
    <div class="mx-auto flex h-16 max-w-7xl items-center justify-between gap-4 px-6 lg:px-8">
      <a class="flex min-w-0 items-center gap-1.5 text-foreground text-lg font-semibold tracking-tight" href="./"><span class="truncate">{{.SiteName}}</span><span class="size-1.5 shrink-0 translate-y-1 rounded-full bg-brand" aria-hidden="true"></span></a>
      <nav class="flex shrink-0 items-center gap-1" aria-label="首页">
        <ul class="mr-2 hidden items-center gap-1 text-sm text-muted-foreground md:flex">{{if .Featured}}<li><a class="rounded-md px-3 py-2 text-muted-foreground transition-colors hover:text-foreground" href="#ph-plans">套餐</a></li>{{end}}{{if .Regions}}<li><a class="rounded-md px-3 py-2 text-muted-foreground transition-colors hover:text-foreground" href="#ph-regions">覆盖地区</a></li>{{end}}{{if .AppGroups}}<li><a class="rounded-md px-3 py-2 text-muted-foreground transition-colors hover:text-foreground" href="#ph-apps">下载 App</a></li>{{end}}{{if .FAQ}}<li><a class="rounded-md px-3 py-2 text-muted-foreground transition-colors hover:text-foreground" href="#ph-faq">常见问题</a></li>{{end}}</ul>{{if .CanSignup}}
        <a class="inline-flex h-8 items-center rounded-md px-3 text-sm font-medium text-foreground transition-colors hover:bg-accent" href="#/login">登录</a>
        <a class="inline-flex h-8 items-center rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground transition-opacity hover:opacity-90" href="#/register">注册</a>{{else}}
        <a class="inline-flex h-8 items-center rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground transition-opacity hover:opacity-90" href="#/login">登录</a>{{end}}
      </nav>
    </div>
  </header>
  <main>
    <section class="relative" aria-labelledby="ph-title">
      <div class="ph-dots pointer-events-none absolute inset-x-0 top-0 h-[560px]" aria-hidden="true"></div>
      <div class="relative mx-auto grid max-w-7xl items-center gap-10 px-6 pt-12 pb-20 lg:grid-cols-2 lg:gap-12 lg:px-8 lg:pt-20 lg:pb-28">
        <div class="flex flex-col items-start">
          {{if .Regions}}<p class="ph-live inline-flex animate-fade-up items-center gap-2 rounded-full border border-border bg-background px-3 py-1 text-sm text-muted-foreground shadow-xs"><span class="ph-ping relative size-2 rounded-full bg-brand" aria-hidden="true"></span><strong class="font-semibold text-foreground tabular-nums">{{.NodeTotal}}</strong> 个节点在线 · 覆盖 {{len .Regions}} 个地区</p>{{end}}
          <h1 id="ph-title" class="mt-6 animate-fade-up text-4xl leading-[1.1] font-bold tracking-tight text-balance [animation-delay:80ms] sm:text-5xl lg:text-6xl">{{.Title}}{{if .TitleEnd}}<span class="ph-title-end text-brand">{{.TitleEnd}}</span>{{end}}</h1>
          <p class="mt-6 max-w-xl animate-fade-up text-lg text-muted-foreground [animation-delay:160ms] lg:text-xl">一条链接，添加到 App 就能用。{{range .Intro}}{{.}}{{end}}</p>
          {{if .CanSignup}}<p class="mt-8 flex w-full animate-fade-up flex-col gap-3 [animation-delay:240ms] sm:w-auto sm:flex-row"><a class="group inline-flex h-11 items-center justify-center gap-2 rounded-md bg-primary px-6 text-base font-medium text-primary-foreground transition-opacity hover:opacity-90" href="#/register">注册，选个套餐 {{template "i-arrow"}}</a><a class="inline-flex h-11 items-center justify-center rounded-md border border-border bg-background px-6 text-base font-medium text-foreground shadow-xs transition-colors hover:bg-accent" href="#/login">我有账号，登录</a></p>{{if .Invite}}<p class="ph-cta-note mt-3 text-sm text-muted-foreground">注册需要邀请码，可向好友要</p>{{end}}{{else}}<p class="mt-8 flex w-full animate-fade-up [animation-delay:240ms] sm:w-auto"><a class="group inline-flex h-11 w-full items-center justify-center gap-2 rounded-md bg-primary px-6 text-base font-medium text-primary-foreground transition-opacity hover:opacity-90 sm:w-auto" href="#/login">登录 {{template "i-arrow"}}</a></p><p class="ph-cta-note mt-3 text-sm text-muted-foreground">注册已关闭，已有账号请直接登录</p>{{end}}
          {{with .Offer}}<div class="ph-offer mt-10 flex animate-fade-up items-end gap-6 border-t border-border pt-6 [animation-delay:320ms]">
            <p class="flex flex-col"><span class="ph-offer-k text-sm text-muted-foreground">{{.Name}} · {{if .Badge}}{{.Badge}}{{else}}{{.Kind}}{{end}}</span><span class="mt-1 flex items-baseline gap-1 tabular-nums">{{if .Cur}}<span class="text-2xl font-semibold">{{.Cur}}</span>{{end}}<span class="text-5xl font-bold tracking-tight text-primary">{{.Amt}}</span>{{if .Per}}<span class="text-lg text-muted-foreground">{{.Per}}</span>{{end}}</span></p>
            {{if .Usage}}<p class="hidden pb-1.5 text-sm text-muted-foreground sm:block">{{.Usage}}{{if .PriceNote}}<br />{{.PriceNote}}{{end}}</p>{{end}}
          </div>{{end}}
        </div>
        <div class="relative" aria-hidden="true">{{with .Stage}}
          <div class="relative mx-auto flex min-h-[420px] items-center justify-center rounded-2xl border border-border/60 bg-muted p-6 lg:min-h-[560px] lg:p-12">
            <div class="relative w-full max-w-sm animate-fade-up overflow-hidden rounded-xl border border-border bg-card p-6 text-card-foreground shadow-lg shadow-black/5 [animation-delay:200ms]">
              <span class="ph-beam"></span>
              <p class="flex items-center justify-between gap-2 text-sm text-muted-foreground"><span class="truncate">{{.Eyebrow}}</span>{{if .Timed}}<span class="shrink-0 rounded-md bg-secondary px-2 py-0.5 text-xs font-medium text-secondary-foreground">还剩 23 天</span>{{end}}</p>
              <p class="ph-pc-name mt-2 text-2xl font-semibold tracking-tight">{{.PlanName}}</p>
              <p class="mt-6 text-5xl font-bold tracking-tight tabular-nums">62<span class="text-2xl text-muted-foreground">%</span></p>
              <p class="mt-1 text-sm text-muted-foreground">本期剩余{{if .Usage}} · {{.Usage}}{{end}}</p>
              <p class="mt-4 h-2 overflow-hidden rounded-full bg-secondary"><span class="block h-full w-[62%] rounded-full bg-primary"></span></p>{{if .Apps}}
              <ul class="ph-pc-apps mt-6 space-y-2.5 text-sm">{{range $i, $a := .Apps}}
                <li class="flex items-center justify-between gap-3"><span class="truncate">{{$a.Name}} <span class="text-muted-foreground">· {{$a.Platform}}</span></span>{{if eq $i 0}}{{template "i-check"}}{{end}}</li>{{end}}
              </ul>{{end}}
              <p class="mt-6 grid grid-cols-2 gap-2"><span class="inline-flex h-9 items-center justify-center rounded-md bg-primary text-sm font-medium text-primary-foreground">添加到 App</span><span class="inline-flex h-9 items-center justify-center rounded-md border border-border bg-background text-sm font-medium shadow-xs">复制链接</span></p>
            </div>
          </div>{{end}}
        </div>
      </div>
    </section>
    {{if .Regions}}<section class="border-y border-border bg-muted/40" aria-label="规模">
      <dl class="mx-auto grid max-w-7xl grid-cols-3 gap-4 px-6 py-10 text-center sm:gap-8 sm:py-12 lg:px-8">
        <div><dt class="text-xs font-medium text-muted-foreground sm:text-sm">在线节点</dt><dd class="mt-2 text-3xl font-semibold tracking-tight tabular-nums sm:text-5xl lg:text-6xl text-primary">{{.NodeTotal}}</dd></div>
        <div><dt class="text-xs font-medium text-muted-foreground sm:text-sm">覆盖地区</dt><dd class="mt-2 text-3xl font-semibold tracking-tight tabular-nums sm:text-5xl lg:text-6xl text-primary">{{len .Regions}}</dd></div>
        <div><dt class="text-xs font-medium text-muted-foreground sm:text-sm">{{if .AppGroups}}支持的系统{{else}}订阅格式{{end}}</dt><dd class="mt-2 text-3xl font-semibold tracking-tight tabular-nums sm:text-5xl lg:text-6xl text-primary">{{if .AppGroups}}{{len .AppGroups}}{{else}}通用{{end}}</dd></div>
      </dl>
    </section>{{end}}
    <section class="mx-auto max-w-7xl px-6 py-20 lg:px-8 lg:py-28" aria-labelledby="ph-why-h">
      <div class="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
        <h2 id="ph-why-h" class="max-w-2xl text-3xl font-semibold tracking-tight text-balance lg:text-4xl">买完就能用，<br class="hidden sm:inline" />不用折腾配置。</h2>
        <p class="max-w-md text-muted-foreground">从付款到连上，全程在网页和 App 里点几下。</p>
      </div>
      <div class="my-12 h-px w-full bg-border" role="separator"></div>
      <ul class="grid gap-x-12 gap-y-10 md:grid-cols-2 lg:grid-cols-3">
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-link"}}</span><div><h3 class="mb-1 text-lg font-medium">一条链接，全部设备</h3><p class="text-sm leading-relaxed text-muted-foreground">买好后复制一条订阅链接，添加到手机、电脑上的 App 就能用。</p></div></li>
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-globe"}}</span><div><h3 class="mb-1 text-lg font-medium">地区随时切换</h3><p class="text-sm leading-relaxed text-muted-foreground">线路都在订阅里，在 App 里点一下就换地区，不用重新配置。</p></div></li>
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-refresh"}}</span><div><h3 class="mb-1 text-lg font-medium">链接泄露一键换新</h3><p class="text-sm leading-relaxed text-muted-foreground">在「我的套餐」里换一条新链接，旧链接立即失效。</p></div></li>
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-clock"}}</span><div><h3 class="mb-1 text-lg font-medium">按时间或按流量</h3><p class="text-sm leading-relaxed text-muted-foreground">订阅按月、季、年付，每期一份流量；一次性套餐用完即止。</p></div></li>
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-device"}}</span><div><h3 class="mb-1 text-lg font-medium">多台设备同时用</h3><p class="text-sm leading-relaxed text-muted-foreground">每个套餐写明能同时用几台设备，家里人一起用也够。</p></div></li>
        <li class="flex gap-4"><span class="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">{{template "i-chat"}}</span><div><h3 class="mb-1 text-lg font-medium">有问题直接问</h3><p class="text-sm leading-relaxed text-muted-foreground">登录后在「工单支持」里留言，我们会尽快回复。</p></div></li>
      </ul>
    </section>
    {{if .Featured}}<section class="border-t border-border bg-muted/40" id="ph-plans" aria-labelledby="ph-plans-h">
      <div class="mx-auto max-w-7xl px-6 py-20 lg:px-8 lg:py-28">
        <div class="flex flex-col items-center gap-4 text-center">
          <h2 id="ph-plans-h" class="text-4xl font-semibold tracking-tight text-balance lg:text-5xl">套餐</h2>
          <p class="max-w-2xl text-muted-foreground">价格就是你付的钱，没有额外费用。</p>
        </div>
        <ul class="mx-auto mt-14 grid max-w-6xl gap-6 lg:grid-cols-3">{{range .Featured}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
        </ul>
        {{if .More}}<details class="ph-more group mx-auto mt-8 max-w-6xl"><summary class="mx-auto flex w-fit items-center gap-1 rounded-md px-3 py-2 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground">查看全部 {{.PlanTotal}} 个套餐 {{template "i-chev"}}</summary>
          <ul class="mt-8 grid gap-6 lg:grid-cols-3">{{range .More}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
          </ul>
        </details>{{end}}
      </div>
    </section>{{end}}
    {{if .Regions}}<section class="mx-auto max-w-7xl px-6 py-20 lg:px-8 lg:py-28" id="ph-regions" aria-labelledby="ph-regions-h">
      <div class="grid gap-12 lg:grid-cols-[1fr_2fr]">
        <div>
          <h2 id="ph-regions-h" class="text-3xl font-semibold tracking-tight lg:text-4xl">覆盖地区</h2>
          <p class="mt-4 text-muted-foreground">按当前在用的节点数统计，在 App 里随时切换。</p>
        </div>
        <ul class="grid gap-3 sm:grid-cols-2">{{range .Regions}}
          <li class="rounded-xl border border-border bg-card p-5"><p class="flex items-center gap-3"><span class="ph-cc rounded-md bg-secondary px-1.5 py-0.5 font-mono text-xs font-medium">{{.Code}}</span><span class="font-medium">{{.Name}}</span><span class="ml-auto text-sm text-muted-foreground tabular-nums">{{.Nodes}} 个节点</span></p><p class="mt-4 h-1.5 overflow-hidden rounded-full bg-secondary" aria-hidden="true"><span class="block h-full rounded-full bg-primary {{.Bar}}"></span></p></li>{{end}}
        </ul>
      </div>
    </section>{{end}}
    {{if .AppGroups}}<section class="border-t border-border bg-muted/40" id="ph-apps" aria-labelledby="ph-apps-h">
      <div class="mx-auto max-w-7xl px-6 py-20 lg:px-8 lg:py-28">
        <div class="flex flex-col items-center gap-4 text-center">
          <h2 id="ph-apps-h" class="text-4xl font-semibold tracking-tight lg:text-5xl">下载 App</h2>
          <p class="max-w-2xl text-muted-foreground">买好套餐后，把链接添加到这些 App 里就能用。</p>
        </div>
        <fieldset class="ph-dl mx-auto mt-12 max-w-4xl">
          <legend class="sr-only">你用什么设备</legend>{{range $i, $g := .AppGroups}}
          <input class="ph-os sr-only" type="radio" name="ph-os" id="ph-os-{{$i}}" data-os="{{$g.Key}}"{{if eq $i 0}} checked{{end}} />{{end}}
          <div class="ph-tabs mx-auto flex w-fit max-w-full flex-wrap justify-center gap-1 rounded-lg bg-muted p-1 ring-1 ring-border/60" data-tabs="{{len .AppGroups}}">{{range $i, $g := .AppGroups}}<label class="ph-tab-{{$i}} cursor-pointer rounded-md px-4 py-1.5 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground" for="ph-os-{{$i}}">{{$g.Tab}}</label>{{end}}</div>
          <div class="mt-8">{{range $i, $g := .AppGroups}}
            <div class="ph-pane ph-pane-{{$i}} gap-8 rounded-2xl border border-border bg-card p-6 md:grid-cols-2 md:p-10">
              <div class="flex flex-col items-start">
                <h3 class="text-sm font-medium text-muted-foreground">{{$g.Platform}}</h3>
                <p class="mt-1 text-3xl font-semibold tracking-tight">{{$g.Main.Name}}</p>
                {{if $g.Where}}<p class="mt-2 text-sm text-muted-foreground">{{$g.Where}}</p>{{end}}
                <a class="group mt-6 inline-flex h-10 w-full items-center justify-center gap-2 rounded-md bg-primary px-5 text-sm font-medium text-primary-foreground transition-opacity hover:opacity-90 sm:w-auto" href="{{$g.Main.URL}}" target="_blank" rel="noopener noreferrer">去下载 {{$g.Main.Name}} {{template "i-arrow"}}</a>
                {{if $g.Others}}<p class="mt-4 text-sm text-muted-foreground">也可以用：{{range $j, $o := $g.Others}}{{if $j}}、{{end}}<a class="font-medium text-foreground underline underline-offset-4" href="{{$o.URL}}" target="_blank" rel="noopener noreferrer">{{$o.Name}}</a>{{end}}</p>{{end}}
              </div>
              <ol class="space-y-4 border-t border-border pt-6 md:border-t-0 md:border-l md:pt-0 md:pl-8">
                <li class="flex gap-3"><span class="flex size-6 shrink-0 items-center justify-center rounded-full bg-secondary text-xs font-semibold">1</span><span>装好 <strong class="font-semibold">{{$g.Main.Name}}</strong></span></li>
                <li class="flex gap-3"><span class="flex size-6 shrink-0 items-center justify-center rounded-full bg-secondary text-xs font-semibold">2</span><span>买好套餐后，在「我的套餐」点 <strong class="font-semibold">添加到 App</strong></span></li>
                <li class="flex gap-3"><span class="flex size-6 shrink-0 items-center justify-center rounded-full bg-secondary text-xs font-semibold">3</span><span>回到 {{$g.Main.Name}}，打开开关就能用</span></li>
              </ol>
            </div>{{end}}
          </div>
        </fieldset>
      </div>
    </section>{{end}}
    {{if .FAQ}}<section class="mx-auto max-w-7xl px-6 py-20 lg:px-8 lg:py-28" id="ph-faq" aria-labelledby="ph-faq-h">
      <div class="grid gap-10 md:grid-cols-2">
        <div class="flex flex-col gap-6 md:sticky md:top-24 md:self-start">
          <h2 id="ph-faq-h" class="text-4xl font-semibold tracking-tight">常见问题<br /><span class="text-muted-foreground/70">我们来回答。</span></h2>
          <p class="text-lg text-muted-foreground">没找到答案？登录后在「工单支持」里问我们。</p>
        </div>
        <div class="divide-y divide-border border-y border-border">{{range $i, $f := .FAQ}}
          <details class="ph-qa group"{{if eq $i 0}} open{{end}}><summary class="flex items-center justify-between gap-4 py-5 text-left font-medium transition-colors hover:text-muted-foreground">{{$f.Q}}<span class="shrink-0 transition-transform duration-200 group-open:rotate-180">{{template "i-chev"}}</span></summary><div class="space-y-2 pb-5 text-muted-foreground">{{range $f.A}}<p>{{.}}</p>{{end}}</div></details>{{end}}
        </div>
      </div>
    </section>{{end}}
    <section class="px-6 pb-20 lg:px-8 lg:pb-28" aria-labelledby="ph-go-h">
      <div class="relative mx-auto max-w-7xl overflow-hidden rounded-2xl bg-neutral-900 px-6 py-16 text-center text-white ring-1 ring-transparent lg:py-20 dark:ring-white/10">
        <h2 id="ph-go-h" class="text-3xl font-semibold tracking-tight text-balance lg:text-5xl">三步就能用上。</h2>
        <p class="mx-auto mt-4 max-w-xl text-white/70 lg:text-lg">{{if .CanSignup}}注册{{else}}登录{{end}} → 选套餐 → 添加到 App。</p>
        <p class="mt-8 flex flex-col justify-center gap-3 sm:flex-row">{{if .CanSignup}}<a class="group inline-flex h-11 items-center justify-center gap-2 rounded-md bg-white px-6 font-medium text-neutral-900 transition-opacity hover:opacity-90" href="#/register">注册 {{template "i-arrow"}}</a><a class="inline-flex h-11 items-center justify-center rounded-md border border-white/25 px-6 font-medium text-white transition-colors hover:bg-white/10" href="#/login">登录</a>{{else}}<a class="group inline-flex h-11 items-center justify-center gap-2 rounded-md bg-white px-6 font-medium text-neutral-900 transition-opacity hover:opacity-90" href="#/login">登录 {{template "i-arrow"}}</a>{{end}}</p>
      </div>
    </section>
  </main>
  <footer class="border-t border-border">
    <div class="mx-auto max-w-7xl px-6 py-16 lg:px-8">
      <div class="grid grid-cols-2 gap-8 lg:grid-cols-6">
        <div class="col-span-2 lg:col-span-4">
          <p class="flex items-center gap-1.5 text-lg font-semibold tracking-tight">{{.SiteName}}<span class="size-1.5 translate-y-1 rounded-full bg-brand" aria-hidden="true"></span></p>
          <p class="mt-4 max-w-xs text-sm text-muted-foreground">{{.Title}}{{.TitleEnd}}</p>
        </div>
        <div><h3 class="mb-4 text-sm font-semibold">产品</h3><ul class="space-y-3 text-sm text-muted-foreground">{{if .Featured}}<li><a class="text-muted-foreground hover:text-foreground" href="#ph-plans">套餐</a></li>{{end}}{{if .Regions}}<li><a class="text-muted-foreground hover:text-foreground" href="#ph-regions">覆盖地区</a></li>{{end}}{{if .AppGroups}}<li><a class="text-muted-foreground hover:text-foreground" href="#ph-apps">下载 App</a></li>{{end}}{{if .FAQ}}<li><a class="text-muted-foreground hover:text-foreground" href="#ph-faq">常见问题</a></li>{{end}}</ul></div>
        <div><h3 class="mb-4 text-sm font-semibold">账号</h3><ul class="space-y-3 text-sm text-muted-foreground"><li><a class="text-muted-foreground hover:text-foreground" href="#/login">登录</a></li>{{if .CanSignup}}<li><a class="text-muted-foreground hover:text-foreground" href="#/register">注册</a></li>{{end}}</ul></div>
      </div>
      <p class="mt-12 border-t border-border pt-8 text-xs text-muted-foreground">© {{.SiteName}}</p>
    </div>
  </footer>
</div>{{define "plan"}}
          <li class="relative flex h-full flex-col rounded-xl border bg-background p-6{{if .P.Badge}} ph-rec border-primary shadow-lg shadow-black/5 ring-1 ring-primary{{else}} border-border{{end}}">
            <article class="flex h-full flex-col">
              <p class="text-sm text-muted-foreground">{{.P.Kind}}</p>
              <h3 class="mt-1 text-2xl font-medium">{{.P.Name}}</h3>
              <p class="mt-4 flex items-baseline gap-1 tabular-nums">{{if .P.Cur}}<span class="text-xl font-semibold">{{.P.Cur}}</span>{{end}}<span class="text-[2.875rem] leading-[1.05] font-semibold tracking-tight">{{.P.Amt}}</span>{{if .P.Per}}<span class="text-muted-foreground">{{.P.Per}}</span>{{end}}</p>
              <p class="mt-1 min-h-4 text-xs text-muted-foreground">{{.P.PriceNote}}</p>
              <p class="mt-4 min-h-7 text-lg font-medium">{{.P.Desc}}</p>
              {{if .CanSignup}}<a class="group mt-6 inline-flex h-10 w-full items-center justify-center gap-2 rounded-md px-4 text-sm font-medium transition-opacity{{if .P.Badge}} bg-primary text-primary-foreground hover:opacity-90{{else}} border border-border bg-background text-foreground shadow-xs hover:bg-accent{{end}}" href="#/register" aria-label="购买{{.P.Name}}">购买 {{template "i-arrow"}}</a>{{else}}<a class="mt-6 inline-flex h-10 w-full items-center justify-center rounded-md border border-border bg-background px-4 text-sm font-medium text-foreground shadow-xs transition-colors hover:bg-accent" href="#/login" aria-label="登录后购买{{.P.Name}}">登录后购买</a>{{end}}
              {{if .P.Facts}}<ul class="mt-6 flex flex-col gap-3">{{range .P.Facts}}<li class="flex items-center gap-3">{{template "i-check"}}{{.}}</li>{{end}}</ul>{{end}}
            </article>
            {{if .P.Badge}}<span class="absolute top-0 left-1/2 -translate-x-1/2 -translate-y-1/2 rounded-full bg-primary px-4 py-1 text-xs font-medium text-primary-foreground">{{.P.Badge}}</span>{{end}}
          </li>{{end}}{{define "i-arrow"}}<svg class="size-4 transition-transform group-hover:translate-x-0.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12h14"/><path d="m12 5 7 7-7 7"/></svg>{{end}}{{define "i-check"}}<svg class="size-4 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>{{end}}{{define "i-chev"}}<svg class="size-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>{{end}}{{define "i-link"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>{{end}}{{define "i-globe"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/></svg>{{end}}{{define "i-refresh"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/></svg>{{end}}{{define "i-clock"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/></svg>{{end}}{{define "i-device"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="14" height="20" x="5" y="2" rx="2"/><path d="M12 18h.01"/></svg>{{end}}{{define "i-chat"}}<svg class="size-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M7.9 20A9 9 0 1 0 4 16.1L2 22Z"/></svg>{{end}}`

type homePlanCtx struct {
	P         homePlanView
	CanSignup bool
}

var homeTmpl = template.Must(template.New("home").Funcs(template.FuncMap{
	"planCtx": func(p homePlanView, canSignup bool) homePlanCtx { return homePlanCtx{P: p, CanSignup: canSignup} },
}).Parse(homeHTML))

func renderHome(h Home) string {
	v := homeView{
		SiteName:  h.SiteName,
		Title:     h.Tagline,
		CanSignup: h.Signup == SignupOpen || h.Signup == SignupInvite,
		Invite:    h.Signup == SignupInvite,
		Intro:     paragraphs(h.Intro),
		Regions:   homeRegionViews(h.Regions),
		AppGroups: homeAppGroups(h.Apps),
	}
	if v.Title == "" {
		v.Title = h.SiteName
	}
	v.Title, v.TitleEnd = splitTitleEnd(v.Title)
	v.JoinHref = "#/login"
	if v.CanSignup {
		v.JoinHref = "#/register"
	}
	// 推荐的排在前面，其余保持原顺序；只露前几张
	plans := make([]homePlanView, 0, len(h.Plans))
	for _, p := range h.Plans {
		plans = append(plans, homePlanViewOf(p))
	}
	slices.SortStableFunc(plans, func(a, b homePlanView) int { return homeRecRank(a.HomePlan) - homeRecRank(b.HomePlan) })
	v.PlanTotal = len(plans)
	if len(plans) > homeFeaturedPlans {
		v.Featured, v.More = plans[:homeFeaturedPlans], plans[homeFeaturedPlans:]
	} else {
		v.Featured = plans
	}
	for _, r := range h.Regions {
		v.NodeTotal += r.Nodes
	}
	if len(plans) > 0 {
		v.Offer = &plans[0]
	}
	v.Stage = homeStageOf(h, plans)
	for _, f := range h.FAQ {
		v.FAQ = append(v.FAQ, homeFAQView{Q: f.Q, A: paragraphs(f.A)})
	}
	var buf bytes.Buffer
	if err := homeTmpl.Execute(&buf, v); err != nil {
		return ""
	}
	return buf.String()
}

func homeRecRank(p HomePlan) int {
	if p.Badge != "" {
		return 0
	}
	return 1
}

// homePlanViewOf 把主价签拆成币符、金额、单位（与选购页的价签同形），用量拆成一条条。
func homePlanViewOf(p HomePlan) homePlanView {
	v := homePlanView{HomePlan: p, Amt: p.Price}
	rest := p.Price
	if after, ok := strings.CutPrefix(rest, "¥"); ok {
		v.Cur, rest = "¥", after
	}
	if amt, per, ok := strings.Cut(rest, " / "); ok {
		v.Amt, v.Per = amt, "/ "+per
	} else {
		v.Amt = rest
	}
	for _, f := range strings.Split(p.Usage, " · ") {
		if f = strings.TrimSpace(f); f != "" {
			v.Facts = append(v.Facts, f)
		}
	}
	return v
}

// homeRegionViews 按节点数从多到少排（同数保持原顺序），长度条按占最多那个地区的比例向上取整到 10% 一档。
func homeRegionViews(regions []HomeRegion) []homeRegionView {
	if len(regions) == 0 {
		return nil
	}
	out := make([]homeRegionView, 0, len(regions))
	most := 0
	for _, r := range regions {
		out = append(out, homeRegionView{HomeRegion: r})
		most = max(most, r.Nodes)
	}
	slices.SortStableFunc(out, func(a, b homeRegionView) int { return b.Nodes - a.Nodes })
	for i := range out {
		out[i].Bar = "ph-w-" + strconv.Itoa(homeBarStep(out[i].Nodes, most))
	}
	return out
}

// homeBarStep 是 n 占 most 的比例向上取整到十分之几（1…10）：有节点的地区至少一档，不会画成空条。
func homeBarStep(n, most int) int {
	if most <= 0 || n <= 0 {
		return 1
	}
	return min(10, max(1, (n*10+most-1)/most))
}

// homeAppGroups 按系统分组：已知系统按 homePlatforms 的顺序，表外的按出现顺序排在后面；同系统第一个是主推。
func homeAppGroups(apps []HomeApp) []homeAppGroup {
	var groups []homeAppGroup
	for _, a := range apps {
		i := slices.IndexFunc(groups, func(g homeAppGroup) bool { return g.Platform == a.Platform })
		if i >= 0 {
			groups[i].Others = append(groups[i].Others, a)
			continue
		}
		g := homeAppGroup{Tab: a.Platform, Platform: a.Platform, Main: a}
		if k := slices.IndexFunc(homePlatforms, func(p homePlatform) bool { return p.Name == a.Platform }); k >= 0 {
			g.Key, g.Tab, g.Where = homePlatforms[k].Key, homePlatforms[k].Tab, homePlatforms[k].Where
		}
		groups = append(groups, g)
	}
	slices.SortStableFunc(groups, func(a, b homeAppGroup) int { return homePlatformRank(a) - homePlatformRank(b) })
	if len(groups) > homeMaxPlatforms {
		groups = groups[:homeMaxPlatforms]
	}
	return groups
}

func homePlatformRank(g homeAppGroup) int {
	if k := slices.IndexFunc(homePlatforms, func(p homePlatform) bool { return p.Name == g.Platform }); k >= 0 {
		return k
	}
	return len(homePlatforms)
}

func homeStageOf(h Home, plans []homePlanView) homeStage {
	s := homeStage{Eyebrow: h.SiteName, PlanName: "我的套餐"}
	if len(plans) > 0 {
		p := plans[0]
		s.PlanName, s.Usage, s.Timed = p.Name, p.Usage, p.Kind == "按时间"
		if p.Kind != "" {
			s.Eyebrow += " · " + p.Kind
		}
	}
	for _, a := range h.Apps {
		if len(s.Apps) == homeStageApps {
			break
		}
		if slices.ContainsFunc(s.Apps, func(x homeStageApp) bool { return x.Name == a.Name }) {
			continue
		}
		s.Apps = append(s.Apps, homeStageApp{Name: a.Name, Platform: a.Platform})
	}
	return s
}

// splitTitleEnd 把标题末尾的一个句号（。．.！!）拆出来单独上色；只剩句号或没有句号时原样返回。
func splitTitleEnd(title string) (string, string) {
	for _, end := range []string{"。", "．", ".", "！", "!"} {
		if rest, ok := strings.CutSuffix(title, end); ok && strings.TrimSpace(rest) != "" {
			return rest, end
		}
	}
	return title, ""
}
