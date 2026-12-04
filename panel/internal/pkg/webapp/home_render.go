package webapp

// 首页片段的模板与视图：版式照用户定稿的展示稿（首屏左文右图、套餐、覆盖地区、下载 App、常见问题、收尾按钮）。
// 片段里不能有脚本与内联样式：展开收起只用 <details>，设备页签是 radio + label（home.css 按 :checked 显隐），
// 柱高、条长都是 CSS 类（地区条按节点数占最大值的比例在这里算好档位类名）。
// 首屏右栏是装饰用的产品界面（aria-hidden），文字信息都在左栏。

import (
	"bytes"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// homeFeaturedPlans 是首页直接露出的套餐张数，其余收进「查看全部」。
	homeFeaturedPlans = 3
	// homeMaxPlatforms 是设备页签的上限（home.css 按位置写了这么多个页签的显隐规则）。
	homeMaxPlatforms = 6
	// homeStageApps 是首屏装饰卡「选你装的 App」里列几个 App。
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

// homeStage 是首屏右栏装饰卡里的字：套餐名、用量取第一张套餐，App 名取下载 App 的前几个，地区取节点最多的。
type homeStage struct {
	Eyebrow  string
	PlanName string
	Usage    string
	Timed    bool // 按时间的套餐才出「还剩 N 天」
	Apps     []homeStageApp
	AddTo    string
	Region   string
}

type homeStageApp struct {
	Tile, Name, Platform string
}

const homeHTML = `<div id="ph-home" class="ph">
  <div class="ph-glow" aria-hidden="true"></div>
  <header class="ph-wrap ph-top">
    <a class="ph-brand" href="./"><span class="ph-word">{{.SiteName}}</span><span class="ph-dot" aria-hidden="true"></span></a>
    <nav class="ph-nav" aria-label="首页">
      <ul class="ph-links">{{if .Featured}}<li><a href="#ph-plans">套餐</a></li>{{end}}{{if .Regions}}<li><a href="#ph-regions">覆盖地区</a></li>{{end}}{{if .AppGroups}}<li><a href="#ph-apps">下载 App</a></li>{{end}}{{if .FAQ}}<li><a href="#ph-faq">常见问题</a></li>{{end}}</ul>{{if .CanSignup}}
      <a class="ph-btn ph-btn-ghost ph-btn-sm" href="#/login">登录</a>
      <a class="ph-btn ph-btn-sm" href="#/register">注册</a>{{else}}
      <a class="ph-btn ph-btn-sm" href="#/login">登录</a>{{end}}
    </nav>
  </header>
  <main>
    <section class="ph-wrap ph-hero" aria-labelledby="ph-title">
      <div class="ph-hero-text">
        {{if .Regions}}<p class="ph-live ph-in"><span class="ph-pulse" aria-hidden="true"></span><strong>{{.NodeTotal}}</strong> 个节点在线 · 覆盖 {{len .Regions}} 个地区</p>{{end}}
        <h1 id="ph-title" class="ph-title ph-in">{{.Title}}{{if .TitleEnd}}<span class="ph-title-end">{{.TitleEnd}}</span>{{end}}</h1>
        <p class="ph-tagline ph-in">一条链接，添加到 App 就能用。</p>
        {{range .Intro}}<p class="ph-intro ph-in">{{.}}</p>{{end}}
        {{if .CanSignup}}<p class="ph-cta ph-in"><a class="ph-btn ph-btn-lg" href="#/register">注册，选个套餐 <span class="ph-arr" aria-hidden="true">→</span></a><a class="ph-btn ph-btn-lg ph-btn-soft" href="#/login">我有账号，登录</a></p>{{if .Invite}}<p class="ph-cta-note">注册需要邀请码，可向好友要</p>{{end}}{{else}}<p class="ph-cta ph-in"><a class="ph-btn ph-btn-lg" href="#/login">登录 <span class="ph-arr" aria-hidden="true">→</span></a></p><p class="ph-cta-note">注册已关闭，已有账号请直接登录</p>{{end}}
        <ol class="ph-steps ph-in" aria-label="怎么开始用">
          <li><span class="ph-step-n" aria-hidden="true">1</span>选套餐、付款</li>
          <li><span class="ph-step-n" aria-hidden="true">2</span>复制链接</li>
          <li><span class="ph-step-n" aria-hidden="true">3</span>添加到 App</li>
        </ol>
      </div>
      <div class="ph-stage" aria-hidden="true">{{with .Stage}}{{if .Apps}}
        <div class="ph-st-apps">
          <p class="ph-eyebrow">添加到 App</p>
          <p class="ph-st-apps-t">选你装的 App</p>{{range $i, $a := .Apps}}
          <p class="ph-st-app{{if eq $i 0}} ph-chosen{{end}}"><span class="ph-tile">{{$a.Tile}}</span><span>{{$a.Name}}{{if eq $i 0}} <i class="ph-ck">✓</i>{{end}}<em>{{$a.Platform}}</em></span></p>{{end}}
        </div>{{end}}
        <div class="ph-sc">
          <p class="ph-sc-head"><span class="ph-eyebrow">{{.Eyebrow}}</span>{{if .Timed}}<span class="ph-pill">还剩 23 天</span>{{end}}</p>
          <p class="ph-sc-name">{{.PlanName}}</p>
          <p class="ph-sc-big"><span class="ph-sc-v">62</span><span class="ph-sc-u">%</span></p>
          <p class="ph-sc-meta">本期剩余{{if .Usage}} · {{.Usage}}{{end}}</p>
          <p class="ph-bar"><i></i></p>
          <p class="ph-sc-days"><i></i><i></i><i></i><i></i><i></i><i></i><i></i></p>
          <p class="ph-sc-days-x"><span>一</span><span>二</span><span>三</span><span>四</span><span>五</span><span>六</span><span>今天</span></p>
          <p class="ph-sc-foot"><span class="ph-btn ph-sc-add">添加到 App</span><span class="ph-btn ph-btn-soft ph-sc-copy">复制链接</span></p>
        </div>
        <p class="ph-st-status">
          <span class="ph-st-s ph-s1"><i class="ph-ok">✓</i>已复制链接 <em>····a1b2</em></span>
          <span class="ph-st-s ph-s2"><i class="ph-spin"></i>正在添加到 {{if .AddTo}}{{.AddTo}}{{else}}App{{end}}</span>
          <span class="ph-st-s ph-s3"><span class="ph-pulse"></span>已连上{{if .Region}} · {{.Region}}{{end}}</span>
        </p>{{end}}
      </div>
    </section>
    {{if .Featured}}<section class="ph-sec" id="ph-plans" aria-labelledby="ph-plans-h">
      <div class="ph-wrap">
        <div class="ph-head">
          <div><h2 id="ph-plans-h" class="ph-h2">套餐</h2><p class="ph-sub">价格就是你付的钱，没有额外费用。</p></div>
          <a class="ph-btn ph-btn-soft ph-btn-sm" href="{{.JoinHref}}">看全部套餐 <span class="ph-arr" aria-hidden="true">→</span></a>
        </div>
        <ul class="ph-plans">{{range .Featured}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
        </ul>
        {{if .More}}<details class="ph-more"><summary class="ph-more-sum">查看全部 {{.PlanTotal}} 个套餐</summary>
          <ul class="ph-plans">{{range .More}}{{template "plan" (planCtx . $.CanSignup)}}{{end}}
          </ul>
        </details>{{end}}
      </div>
    </section>{{end}}
    {{if .Regions}}<section class="ph-sec" id="ph-regions" aria-labelledby="ph-regions-h">
      <div class="ph-wrap">
        <div class="ph-head"><div><h2 id="ph-regions-h" class="ph-h2">覆盖地区</h2><p class="ph-sub">按当前在用的节点数统计。</p></div></div>
        <div class="ph-cov">
          <div class="ph-cov-sum">
            <p class="ph-cov-n"><strong>{{.NodeTotal}}</strong><span>个节点</span></p>
            <p class="ph-cov-n"><strong>{{len .Regions}}</strong><span>个地区</span></p>
            <p class="ph-cov-note">在 App 里随时切换地区。</p>
          </div>
          <ul class="ph-cov-list">{{range .Regions}}
            <li><span class="ph-cc">{{.Code}}</span><span class="ph-cov-name">{{.Name}}</span><span class="ph-trk" aria-hidden="true"><i class="{{.Bar}}"></i></span><span class="ph-cov-c">{{.Nodes}} 个节点</span></li>{{end}}
          </ul>
        </div>
      </div>
    </section>{{end}}
    {{if .AppGroups}}<section class="ph-sec" id="ph-apps" aria-labelledby="ph-apps-h">
      <div class="ph-wrap">
        <div class="ph-head"><div><h2 id="ph-apps-h" class="ph-h2">下载 App</h2><p class="ph-sub">买好套餐后，把链接添加到这些 App 里就能用。</p></div></div>
        <fieldset class="ph-dl">
          <legend class="ph-sr">你用什么设备</legend>{{range $i, $g := .AppGroups}}
          <input class="ph-sr ph-os" type="radio" name="ph-os" id="ph-os-{{$i}}" data-os="{{$g.Key}}"{{if eq $i 0}} checked{{end}} />{{end}}
          <div class="ph-seg ph-n-{{len .AppGroups}}">{{range $i, $g := .AppGroups}}<label for="ph-os-{{$i}}">{{$g.Tab}}</label>{{end}}</div>
          <div class="ph-dl-panes">{{range .AppGroups}}
            <div class="ph-dl-pane">
              <div class="ph-dl-app">
                <h3 class="ph-dl-pf">{{.Platform}}</h3>
                <p class="ph-dl-an">{{.Main.Name}}</p>
                {{if .Where}}<p class="ph-dl-wh">{{.Where}}</p>{{end}}
                <a class="ph-btn" href="{{.Main.URL}}" target="_blank" rel="noopener noreferrer">去下载 {{.Main.Name}} <span class="ph-arr" aria-hidden="true">→</span></a>
                {{if .Others}}<p class="ph-dl-more">也可以用：{{range $j, $o := .Others}}{{if $j}}、{{end}}<a href="{{$o.URL}}" target="_blank" rel="noopener noreferrer">{{$o.Name}}</a>{{end}}</p>{{end}}
              </div>
              <ol class="ph-dl-steps">
                <li><span>装好 <strong>{{.Main.Name}}</strong></span></li>
                <li><span>买好套餐后，在「我的套餐」点 <strong>添加到 App</strong></span></li>
                <li><span>回到 {{.Main.Name}}，打开开关就能用</span></li>
              </ol>
            </div>{{end}}
          </div>
        </fieldset>
      </div>
    </section>{{end}}
    {{if .FAQ}}<section class="ph-sec" id="ph-faq" aria-labelledby="ph-faq-h">
      <div class="ph-wrap ph-faq-grid">
        <div class="ph-head"><div><h2 id="ph-faq-h" class="ph-h2">常见问题</h2><p class="ph-sub">没找到答案？登录后在「工单支持」里问我们。</p></div></div>
        <div class="ph-faq">{{range $i, $f := .FAQ}}
          <details class="ph-qa"{{if eq $i 0}} open{{end}}><summary class="ph-q">{{$f.Q}}<span class="ph-pm" aria-hidden="true"></span></summary><div class="ph-a">{{range $f.A}}<p>{{.}}</p>{{end}}</div></details>{{end}}
        </div>
      </div>
    </section>{{end}}
    <section class="ph-final" aria-labelledby="ph-go-h">
      <div class="ph-wrap">
        <h2 id="ph-go-h" class="ph-h2">三步就能用上。</h2>
        <p class="ph-sub">{{if .CanSignup}}注册{{else}}登录{{end}} → 选套餐 → 添加到 App。</p>
        <p class="ph-cta">{{if .CanSignup}}<a class="ph-btn ph-btn-lg" href="#/register">注册 <span class="ph-arr" aria-hidden="true">→</span></a><a class="ph-btn ph-btn-lg ph-btn-soft" href="#/login">登录</a>{{else}}<a class="ph-btn ph-btn-lg" href="#/login">登录 <span class="ph-arr" aria-hidden="true">→</span></a>{{end}}</p>
      </div>
    </section>
  </main>
  <footer class="ph-wrap ph-foot">
    <p>© {{.SiteName}}</p>
    <p class="ph-foot-links"><a href="#/login">登录</a>{{if .CanSignup}}<a href="#/register">注册</a>{{end}}</p>
  </footer>
</div>{{define "plan"}}
          <li class="ph-plan">
            <article class="ph-card{{if .P.Badge}} ph-rec{{end}}">
              <p class="ph-kind">{{.P.Kind}}</p>
              <h3 class="ph-plan-name">{{.P.Name}}{{if .P.Badge}} <span class="ph-badge">{{.P.Badge}}</span>{{end}}</h3>
              <p class="ph-desc">{{.P.Desc}}</p>
              <p class="ph-price">{{if .P.Cur}}<span class="ph-cur">{{.P.Cur}}</span>{{end}}<span class="ph-amt">{{.P.Amt}}</span>{{if .P.Per}}<span class="ph-per">{{.P.Per}}</span>{{end}}</p>
              <p class="ph-pnote">{{.P.PriceNote}}</p>
              {{if .P.Facts}}<ul class="ph-facts">{{range .P.Facts}}<li><svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m3.5 8.5 3 3 6-7"/></svg>{{.}}</li>{{end}}</ul>{{end}}
              {{if .CanSignup}}<a class="ph-btn ph-btn-block{{if not .P.Badge}} ph-btn-soft{{end}}" href="#/register" aria-label="购买{{.P.Name}}">购买</a>{{else}}<a class="ph-btn ph-btn-block ph-btn-soft" href="#/login" aria-label="登录后购买{{.P.Name}}">登录后购买</a>{{end}}
            </article>
          </li>{{end}}`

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
	v.Stage = homeStageOf(h, plans, v.Regions)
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

func homeStageOf(h Home, plans []homePlanView, regions []homeRegionView) homeStage {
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
		s.Apps = append(s.Apps, homeStageApp{Tile: homeTile(a.Name), Name: a.Name, Platform: a.Platform})
	}
	if len(s.Apps) > 0 {
		s.AddTo = s.Apps[0].Name
	}
	if len(regions) > 0 {
		s.Region = regions[0].Name
	}
	return s
}

// homeTile 是 App 名的首字（大写），当图标位的字。
func homeTile(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	return string(unicode.ToUpper(r))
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
