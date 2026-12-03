// 用户端首页片段：入口页 <body> 里 #root 之前由服务端输出的首页内容；
// 只用 html/template 自动转义，不出 <script>、<style>、style= 与事件属性（入口页 CSP 是 script-src 'self' 'wasm-unsafe-eval'、style-src 'self'，没有 nonce / hash），
// 样式全在用户端前端的全局样式 customer/home.css 里，类名统一 ph- 前缀。
package webapp

import (
	"context"
	"slices"
	"strings"
	"unicode"
)

// Signup 是首页的注册入口，由装配处按系统设置的注册方式换算（本包不懂设置）。
type Signup int

const (
	// SignupClosed 不开放注册：只给「登录」，套餐卡是「登录后购买」、去登录页。是零值：装配处没给时宁可不出注册入口。
	SignupClosed Signup = iota
	// SignupOpen 开放注册：「注册」「登录」，套餐卡「购买」去注册页。
	SignupOpen
	// SignupInvite 仅凭邀请码注册：入口同开放，首屏按钮下注明需要邀请码。
	SignupInvite
)

// Home 是用户端首页片段的内容，由装配处组好（本包不读设置、不懂套餐）；SiteName 为空时不出片段。
type Home struct {
	SiteName string       // h1 与页头品牌
	Tagline  string       // 站点名下的一句话；可空
	Signup   Signup       // 注册入口；零值是 SignupClosed
	Intro    string       // 介绍，纯文本，按换行分段；可空
	Plans    []HomePlan   // 套餐卡；空则不出这一节
	FAQ      []HomeFAQ    // 常见问题；空则不出这一节
	Regions  []HomeRegion // 覆盖地区；空则不出这一节
	Apps     []HomeApp    // 客户端下载；空则不出这一节
}

// HomeRegion 是「覆盖地区」的一格：Code 是两位大写国家代码，Name 是中文地区名，Nodes 是在用节点数。
type HomeRegion struct {
	Code  string
	Name  string
	Nodes int
}

// HomeApp 是一条客户端下载：Platform 是系统的展示名（如「iPhone / iPad」），URL 只收 https。
type HomeApp struct {
	Platform string
	Name     string
	URL      string
}

// HomePlan 是一张套餐卡；文字都由装配处算好（价格串、用量串）。
type HomePlan struct {
	Name      string // 套餐名
	Kind      string // 「按时间」「一次性」
	Badge     string // 「推荐」；空则不出
	Desc      string // 套餐描述；可空
	Usage     string // 主要用量，如「每期 200G · 3 台设备」
	Price     string // 主价签，如「¥12.00 / 月」
	PriceNote string // 价签下的小字，如「季付 ¥33.00 · 年付 ¥108.00」「有效 30 天」；可空
}

// HomeFAQ 是常见问题的一条；A 按换行分段。
type HomeFAQ struct {
	Q string
	A string
}

// WithHome 让用户端入口页每次请求时调 f 取首页内容，插在 <div id="root"> 之前。f 要便宜（入口页每次回源校验），缓存由 f 自己做；
// f 返回 false（或 SiteName 清洗后为空）时入口与不带本选项时逐字一致（ETag 也一致）。
func WithHome(f func(ctx context.Context) (Home, bool)) Option {
	return func(h *handler) { h.home = f }
}

func (h Home) equal(o Home) bool {
	return h.SiteName == o.SiteName && h.Tagline == o.Tagline && h.Signup == o.Signup && h.Intro == o.Intro &&
		slices.Equal(h.Plans, o.Plans) && slices.Equal(h.FAQ, o.FAQ) &&
		slices.Equal(h.Regions, o.Regions) && slices.Equal(h.Apps, o.Apps)
}

func (h Home) clone() Home {
	out := h
	out.Plans = slices.Clone(h.Plans)
	out.FAQ = slices.Clone(h.FAQ)
	out.Regions = slices.Clone(h.Regions)
	out.Apps = slices.Clone(h.Apps)
	return out
}

func sanitizeMultiline(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeHome(h Home) Home {
	signup := h.Signup
	if signup != SignupOpen && signup != SignupInvite {
		signup = SignupClosed
	}
	out := Home{
		SiteName: sanitizeText(h.SiteName),
		Tagline:  sanitizeText(h.Tagline),
		Signup:   signup,
		Intro:    sanitizeMultiline(h.Intro),
	}
	for _, p := range h.Plans {
		plan := HomePlan{
			Name:      sanitizeText(p.Name),
			Kind:      sanitizeText(p.Kind),
			Badge:     sanitizeText(p.Badge),
			Desc:      strings.Join(strings.Fields(sanitizeMultiline(p.Desc)), " "), // 多行描述按空格接上，不粘连
			Usage:     sanitizeText(p.Usage),
			Price:     sanitizeText(p.Price),
			PriceNote: sanitizeText(p.PriceNote),
		}
		if plan.Name == "" {
			continue
		}
		out.Plans = append(out.Plans, plan)
	}
	for _, f := range h.FAQ {
		q := sanitizeText(f.Q)
		a := sanitizeMultiline(f.A)
		if q == "" || a == "" {
			continue
		}
		out.FAQ = append(out.FAQ, HomeFAQ{Q: q, A: a})
	}
	for _, r := range h.Regions {
		code := strings.ToUpper(sanitizeText(r.Code))
		name := sanitizeText(r.Name)
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' || name == "" || r.Nodes <= 0 {
			continue
		}
		out.Regions = append(out.Regions, HomeRegion{Code: code, Name: name, Nodes: r.Nodes})
	}
	for _, a := range h.Apps {
		app := HomeApp{Platform: sanitizeText(a.Platform), Name: sanitizeText(a.Name), URL: sanitizeText(a.URL)}
		if app.Platform == "" || app.Name == "" || !strings.HasPrefix(app.URL, "https://") || strings.ContainsAny(app.URL, " \t") {
			continue
		}
		out.Apps = append(out.Apps, app)
	}
	return out
}

func paragraphs(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, "\n") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func insertBeforeRoot(doc []byte, frag string) []byte {
	marker := "<div id=\"root\">"
	s := string(doc)
	idx := strings.Index(s, marker)
	if idx < 0 {
		return doc
	}
	insert := frag + "\n    "
	out := s[:idx] + insert + s[idx:]
	return []byte(out)
}
