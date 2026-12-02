package webapp

// 首页片段的模板与视图：版式参照常见的产品官网（首屏、卖点、三步开始、覆盖地区、套餐、下载、常见问题、收尾按钮），
// 卖点与三步的文字写在这里（用户 2026-11-09 定先写死一版通用文案，以后要改再进后台）。
// 片段里不能有脚本：展开收起只用 <details>，图标是不带 style 与事件属性的内联 SVG。

import (
	"bytes"
	"html/template"
	"slices"
)

// homeFeaturedPlans 是首页直接露出的套餐张数，其余收进「查看全部」。
const homeFeaturedPlans = 3

type homeView struct {
	SiteName   string
	Title      string
	CanSignup  bool
	Invite     bool
	Intro      []string
	Featured   []HomePlan
	More       []HomePlan
	PlanTotal  int
	MockPlan   string
	MockRegion string
	FAQ        []homeFAQView
	Regions    []HomeRegion
	NodeTotal  int
	AppGroups  []homeAppGroup
	Features   []homeFeature
}

type homeFAQView struct {
	Q string
	A []string
}

type homeAppGroup struct {
	Platform string
	Apps     []HomeApp
}

type homeFeature struct {
	Icon  template.HTML // 内联 SVG 的内部图形，常量
	Title string
	Text  string
}

// 图标：24×24 描边，currentColor，常量（不来自用户输入）。
var homeFeatures = []homeFeature{
	{Icon: `<path d="M13 2 4 14h7l-1 8 9-12h-7l1-8z"/>`, Title: "高速稳定", Text: "多地区优质线路，晚高峰也流畅；某条线路波动时，换一条就能接着用。"},
	{Icon: `<path d="M10 13a5 5 0 0 0 7.1 0l3-3a5 5 0 0 0-7.1-7.1l-1 1"/><path d="M14 11a5 5 0 0 0-7.1 0l-3 3a5 5 0 0 0 7.1 7.1l1-1"/>`, Title: "一键添加", Text: "复制链接，在 App 里添加一次，以后打开就能连，不用手动配置。"},
	{Icon: `<rect x="2" y="4" width="14" height="10" rx="2"/><path d="M6 18h6"/><rect x="17" y="8" width="5" height="12" rx="1.5"/>`, Title: "全平台通用", Text: "iPhone、安卓、Mac、Windows 一个账号通用，换设备不用重新购买。"},
	{Icon: `<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>`, Title: "加密传输", Text: "连接全程加密，在公共 Wi-Fi 下也更安心。"},
}

const homeHTML = `<div id="ph-home" class="ph">
  <header class="ph-top">
    <div class="ph-wrap ph-top-in">
      <a class="ph-brand" href="./"><span class="ph-mark" aria-hidden="true"></span><span class="ph-brand-name">{{.SiteName}}</span></a>
      <nav class="ph-nav" aria-label="账号">{{if .CanSignup}}
        <a class="ph-link" href="#/login">登录</a>
        <a class="ph-btn ph-btn-sm" href="#/register">注册</a>{{else}}
        <a class="ph-btn ph-btn-sm" href="#/login">登录</a>{{end}}
      </nav>
    </div>
  </header>
  <main class="ph-main">
    <section class="ph-hero" aria-labelledby="ph-title">
      <div class="ph-wrap ph-hero-in">
        <div class="ph-hero-text">
          <p class="ph-eyebrow"><span class="ph-eyebrow-dot" aria-hidden="true"></span>{{.SiteName}}{{if .NodeTotal}} · {{len .Regions}} 个地区 {{.NodeTotal}} 个节点{{end}}</p>
          <h1 id="ph-title" class="ph-title">{{.Title}}</h1>
          {{range .Intro}}<p class="ph-intro">{{.}}</p>{{end}}
          {{if .CanSignup}}<p class="ph-cta"><a class="ph-btn ph-btn-lg" href="#/register">立即注册</a><a class="ph-btn ph-btn-lg ph-btn-soft" href="#/login">登录</a></p>{{if .Invite}}<p class="ph-cta-note">注册需要邀请码，可向好友要</p>{{end}}{{else}}<p class="ph-cta"><a class="ph-btn ph-btn-lg" href="#/login">登录</a></p><p class="ph-cta-note">注册已关闭，已有账号请直接登录</p>{{end}}
          <p class="ph-platforms">支持 iPhone、安卓、Mac 与 Windows</p>
        </div>
        <div class="ph-mock" aria-hidden="true">
          <div class="ph-phone">
            <p class="ph-m-top"><span class="ph-mark"></span>{{.SiteName}}</p>
            <div class="ph-m-card">
              <p class="ph-m-eyebrow">我的套餐</p>
              <p class="ph-m-plan">{{.MockPlan}}</p>
              <p class="ph-m-bar"><span></span></p>
              <p class="ph-m-meta">本期已用 28%</p>
              <p class="ph-m-btn">复制链接</p>
            </div>
            <p class="ph-m-status"><span class="ph-m-on"></span>已连接{{if .MockRegion}} · {{.MockRegion}}{{end}}</p>
          </div>
        </div>
      </div>
    </section>
    <section class="ph-section" aria-labelledby="ph-why-h">
      <div class="ph-wrap">
        <h2 id="ph-why-h" class="ph-h2 ph-center">为速度与稳定而做</h2>
        <p class="ph-sub ph-center">复杂的线路调度放在后台，留给你的只有打开与连接。</p>
        <ul class="ph-features">{{range .Features}}
          <li class="ph-feature"><svg class="ph-ico" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">{{.Icon}}</svg><h3 class="ph-h3">{{.Title}}</h3><p class="ph-text">{{.Text}}</p></li>{{end}}
        </ul>
      </div>
    </section>
    <section class="ph-section ph-soft" aria-labelledby="ph-steps-h">
      <div class="ph-wrap">
        <h2 id="ph-steps-h" class="ph-h2 ph-center">三步开始使用</h2>
        <ol class="ph-steps">
          <li class="ph-step"><span class="ph-step-n" aria-hidden="true">1</span><h3 class="ph-h3">{{if .CanSignup}}注册账号{{else}}登录账号{{end}}</h3><p class="ph-text">{{if .CanSignup}}用邮箱注册，进入用户中心。{{else}}用已有账号登录用户中心。{{end}}</p></li>
          <li class="ph-step"><span class="ph-step-n" aria-hidden="true">2</span><h3 class="ph-h3">选一个套餐</h3><p class="ph-text">按时间或按流量，按自己的用量选。</p></li>
          <li class="ph-step"><span class="ph-step-n" aria-hidden="true">3</span><h3 class="ph-h3">添加到 App</h3><p class="ph-text">复制链接，在 App 里添加，点连接就能用。</p></li>
        </ol>
      </div>
    </section>
    {{if .Regions}}<section class="ph-section" aria-labelledby="ph-regions-h">
      <div class="ph-wrap ph-split">
        <div class="ph-split-text">
          <h2 id="ph-regions-h" class="ph-h2">覆盖 {{len .Regions}} 个地区</h2>
          <p class="ph-sub">节点按地区分布，常用地区都有多条线路可选；数字是现在在用的节点数。</p>
        </div>
        <ul class="ph-regions">{{range .Regions}}
          <li class="ph-region"><span class="ph-cc">{{.Code}}</span><span class="ph-region-name">{{.Name}}</span><span class="ph-region-n">{{.Nodes}} 个节点</span></li>{{end}}
        </ul>
      </div>
    </section>{{end}}
    {{if .Featured}}<section class="ph-section ph-soft" aria-labelledby="ph-plans-h">
      <div class="ph-wrap">
        <h2 id="ph-plans-h" class="ph-h2 ph-center">套餐与价格</h2>
        <ul class="ph-plans">{{range .Featured}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
        </ul>
        {{if .More}}<details class="ph-more"><summary class="ph-more-sum">查看全部 {{.PlanTotal}} 个套餐</summary>
          <ul class="ph-plans">{{range .More}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
          </ul>
        </details>{{end}}
      </div>
    </section>{{end}}
    {{if .AppGroups}}<section class="ph-section" aria-labelledby="ph-apps-h">
      <div class="ph-wrap">
        <h2 id="ph-apps-h" class="ph-h2 ph-center">下载 App</h2>
        <p class="ph-sub ph-center">按你的设备选一个，装好后在用户中心复制链接添加。</p>
        <ul class="ph-apps">{{range .AppGroups}}
          <li class="ph-app"><h3 class="ph-h3">{{.Platform}}</h3><p class="ph-app-links">{{range .Apps}}<a class="ph-app-link" href="{{.URL}}" target="_blank" rel="noopener noreferrer">{{.Name}}</a>{{end}}</p></li>{{end}}
        </ul>
      </div>
    </section>{{end}}
    {{if .FAQ}}<section class="ph-section ph-soft" aria-labelledby="ph-faq-h">
      <div class="ph-wrap ph-narrow">
        <h2 id="ph-faq-h" class="ph-h2 ph-center">常见问题</h2>
        <div class="ph-faq">{{range .FAQ}}
          <details class="ph-qa"><summary class="ph-q">{{.Q}}</summary><div class="ph-a">{{range .A}}<p>{{.}}</p>{{end}}</div></details>{{end}}
        </div>
      </div>
    </section>{{end}}
    <section class="ph-section" aria-labelledby="ph-go-h">
      <div class="ph-wrap">
        <div class="ph-final">
          <h2 id="ph-go-h" class="ph-final-h">现在开始</h2>
          <p class="ph-final-sub">{{if .CanSignup}}注册账号、选好套餐，几分钟就能连上。{{else}}已有账号直接登录，就能继续使用。{{end}}</p>
          <p class="ph-cta ph-cta-center">{{if .CanSignup}}<a class="ph-btn ph-btn-lg ph-btn-light" href="#/register">立即注册</a><a class="ph-btn ph-btn-lg ph-btn-ghost" href="#/login">登录</a>{{else}}<a class="ph-btn ph-btn-lg ph-btn-light" href="#/login">登录</a>{{end}}</p>
        </div>
      </div>
    </section>
  </main>
  <footer class="ph-foot">
    <div class="ph-wrap ph-foot-in">
      <p class="ph-copy">© {{.SiteName}}</p>
      <p class="ph-foot-links"><a class="ph-link" href="#/login">登录</a>{{if .CanSignup}}<a class="ph-link" href="#/register">注册</a>{{end}}</p>
    </div>
  </footer>
</div>{{define "plan"}}
          <li class="ph-plan{{if .P.Badge}} ph-plan-rec{{end}}">
            <article class="ph-card">
              <p class="ph-plan-meta"><span class="ph-kind">{{.P.Kind}}</span>{{if .P.Badge}}<span class="ph-badge">{{.P.Badge}}</span>{{end}}</p>
              <h3 class="ph-plan-name">{{.P.Name}}</h3>
              {{if .P.Desc}}<p class="ph-desc">{{.P.Desc}}</p>{{end}}
              {{if .P.Usage}}<p class="ph-usage">{{.P.Usage}}</p>{{end}}
              <p class="ph-price">{{.P.Price}}</p>
              {{if .P.PriceNote}}<p class="ph-price-note">{{.P.PriceNote}}</p>{{end}}
              {{if .CanSignup}}<a class="ph-btn ph-btn-block" href="#/register" aria-label="购买{{.P.Name}}">购买</a>{{else}}<a class="ph-btn ph-btn-block ph-btn-soft" href="#/login" aria-label="登录后购买{{.P.Name}}">登录后购买</a>{{end}}
            </article>
          </li>{{end}}`

type homePlanCtx struct {
	P         HomePlan
	CanSignup bool
}

var homeTmpl = template.Must(template.New("home").Funcs(template.FuncMap{
	"planCtx": func(p HomePlan, canSignup bool) homePlanCtx { return homePlanCtx{P: p, CanSignup: canSignup} },
}).Parse(homeHTML))

func renderHome(h Home) string {
	v := homeView{
		SiteName:  h.SiteName,
		Title:     h.Tagline,
		CanSignup: h.Signup == SignupOpen || h.Signup == SignupInvite,
		Invite:    h.Signup == SignupInvite,
		Intro:     paragraphs(h.Intro),
		Regions:   h.Regions,
		Features:  homeFeatures,
	}
	if v.Title == "" {
		v.Title = h.SiteName
	}
	// 推荐的排在前面，其余保持原顺序；只露前几张
	plans := slices.Clone(h.Plans)
	slices.SortStableFunc(plans, func(a, b HomePlan) int { return homeRecRank(a) - homeRecRank(b) })
	v.PlanTotal = len(plans)
	if len(plans) > homeFeaturedPlans {
		v.Featured, v.More = plans[:homeFeaturedPlans], plans[homeFeaturedPlans:]
	} else {
		v.Featured = plans
	}
	v.MockPlan = "我的套餐"
	if len(plans) > 0 {
		v.MockPlan = plans[0].Name
	}
	for _, r := range h.Regions {
		v.NodeTotal += r.Nodes
	}
	if len(h.Regions) > 0 {
		v.MockRegion = h.Regions[0].Name
	}
	for _, a := range h.Apps {
		i := slices.IndexFunc(v.AppGroups, func(g homeAppGroup) bool { return g.Platform == a.Platform })
		if i < 0 {
			v.AppGroups = append(v.AppGroups, homeAppGroup{Platform: a.Platform})
			i = len(v.AppGroups) - 1
		}
		v.AppGroups[i].Apps = append(v.AppGroups[i].Apps, a)
	}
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
