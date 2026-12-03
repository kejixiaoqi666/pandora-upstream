package service

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 已知的 XSS 绕过载荷（OWASP 速查表，以及 DOMPurify / bluemonday 历史上的 mXSS 与命名空间混淆用例的同类写法）。
// 净化函数是白名单实现，这里不是为了「再挡一遍黑名单」，而是把「输出重新解析后依然只含白名单」这条性质钉住：
// 净化结果会被浏览器重新解析，任何会在二次解析时变形成危险节点的输出都是缺陷。
var bypassPayloads = []struct{ name, in string }{
	{"实体编码的 javascript 协议", `<a href="&#106;avascript:alert(1)">x</a>`},
	{"十六进制实体", `<a href="&#x6A;avascript:alert(1)">x</a>`},
	{"制表符拆协议", "<a href=\"jav&#x09;ascript:alert(1)\">x</a>"},
	{"换行实体拆协议", "<a href=\"jav&#x0A;ascript:alert(1)\">x</a>"},
	{"冒号实体", `<a href="javascript&colon;alert(1)">x</a>`},
	{"首部空白与大小写", `<a href="  JaVaScRiPt:alert(1)">x</a>`},
	{"vbscript", `<a href="vbscript:msgbox(1)">x</a>`},
	{"blob 协议", `<a href="blob:https://example.test/abc">x</a>`},
	{"filesystem 协议", `<a href="filesystem:https://example.test/temporary/x">x</a>`},
	{"data html 链接", `<a href="data:text/html,<script>alert(1)</script>">x</a>`},
	{"img 协议相对地址", `<img src="//evil.example/x.png">`},
	{"img 反斜杠地址", `<img src="/\evil.example/x.png">`},
	{"img javascript", `<img src="javascript:alert(1)">`},
	{"svg 内脚本", `<svg><script>alert(1)</script></svg>`},
	{"svg onload", `<svg onload=alert(1)>`},
	{"svg xlink:href", `<svg><a xlink:href="javascript:alert(1)"><text>x</text></a></svg>`},
	{"svg animate 改 href", `<svg><a><animate attributeName=href values=javascript:alert(1) /><text>x</text></a></svg>`},
	{"math 命名空间混淆", `<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;/mglyph&gt;&lt;img src onerror=alert(1)&gt;">`},
	{"math 命名空间混淆二", `<math><mtext></p><mglyph><svg><style><img src=x onerror=alert(1)></style>`},
	{"noscript 逃逸", `<noscript><p title="</noscript><img src=x onerror=alert(1)>">`},
	{"textarea 逃逸", `<textarea></textarea><img src=x onerror=alert(1)>`},
	{"title 逃逸", `<title></title><img src=x onerror=alert(1)>`},
	{"xmp 逃逸", `<xmp></xmp><img src=x onerror=alert(1)>`},
	{"plaintext", `<plaintext><img src=x onerror=alert(1)>`},
	{"template", `<template><img src=x onerror=alert(1)></template>`},
	{"base 改写相对地址", `<base href="https://evil.example/"><a href="/login">x</a>`},
	{"link 样式表", `<link rel=stylesheet href="https://evil.example/x.css">`},
	{"embed", `<embed src="https://evil.example/x.swf">`},
	{"applet", `<applet code="x.class"></applet>`},
	{"video source onerror", `<video><source onerror=alert(1)></video>`},
	{"details ontoggle", `<details open ontoggle=alert(1)>x</details>`},
	{"body onload", `<body onload=alert(1)>`},
	{"input autofocus", `<input autofocus onfocus=alert(1)>`},
	{"属性里引号逃逸", `<a title='x" onmouseover="alert(1)'>x</a>`},
	{"反引号属性", "<a title=`x` onmouseover=alert(1)>x</a>"},
	{"标签名里夹斜杠", `<img/src=x/onerror=alert(1)>`},
	{"属性名大小写", `<IMG SRC=x ONERROR=alert(1)>`},
	{"未闭合标签", `<a href="https://example.test" title="x`},
	{"嵌套残缺", `<<script>script>alert(1)<</script>/script>`},
	{"class 里夹其它类", `<div class="slot-a ph-overlay">x</div>`},
	{"a target 具名窗口无 rel", `<a href="https://example.test" target="x">x</a>`},
	{"快捷登录链接", `<a href="/#/quick-login?token=abc">x</a>`},
	{"快捷登录链接多斜杠", `<a href="/#///quick-login/abc">x</a>`},
	{"邮件登录链接", `<a href="https://example.test/#/mail-login?t=1">x</a>`},
	{"meta 刷新", `<meta http-equiv=refresh content="0;url=javascript:alert(1)">`},
	{"form 与 button formaction", `<form><button formaction="https://evil.example">x</button></form>`},
	{"isindex 遗留", `<isindex action="javascript:alert(1)" type=submit>`},
	{"marquee", `<marquee onstart=alert(1)>x</marquee>`},
	{"object data", `<object data="data:text/html,<script>alert(1)</script>"></object>`},
	{"iframe srcdoc", `<iframe srcdoc="<script>alert(1)</script>"></iframe>`},
	{"CDATA", `<![CDATA[<script>alert(1)</script>]]>`},
	{"空字节标签", "<scr\x00ipt>alert(1)</scr\x00ipt>"},
	{"超长属性", `<a title="` + strings.Repeat("x", 100000) + `" onclick="alert(1)">x</a>`},
}

// assertTreeAllowed 把净化结果重新解析一遍，要求每个元素和属性仍在白名单内，且没有危险协议。
func assertTreeAllowed(t *testing.T, name, out string) {
	t.Helper()
	nodes, err := html.ParseFragment(strings.NewReader(out), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		t.Fatalf("%s: 输出无法重新解析: %v", name, err)
	}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if !allowedTags[tag] {
				t.Errorf("%s: 重新解析后出现白名单外的标签 <%s>，输出：%q", name, tag, out)
			}
			for _, a := range n.Attr {
				key := strings.ToLower(a.Key)
				if !globalAttrs[key] && !allowedAttrs[tag][key] {
					t.Errorf("%s: 重新解析后出现白名单外的属性 <%s %s>，输出：%q", name, tag, key, out)
				}
				if key == "href" || key == "src" {
					v := strings.ToLower(normalizeURLRaw(a.Val))
					for _, bad := range []string{"javascript:", "vbscript:", "data:text", "data:image/svg", "blob:", "filesystem:"} {
						if strings.HasPrefix(v, bad) {
							t.Errorf("%s: %s 里出现 %s，输出：%q", name, key, bad, out)
						}
					}
					if key == "src" && !isSitePath(a.Val) && !strings.HasPrefix(v, "data:image/") {
						t.Errorf("%s: img src 不是站内路径或 data:image：%q", name, a.Val)
					}
					if key == "href" && isLoginLink(a.Val) {
						t.Errorf("%s: 出现登录链接 %q", name, a.Val)
					}
				}
				if key == "class" {
					for _, c := range strings.Fields(a.Val) {
						if !slotClassRe.MatchString(c) {
							t.Errorf("%s: 出现非 slot- 类名 %q", name, c)
						}
					}
				}
			}
			if tag == "a" {
				hasTarget, rel := false, ""
				for _, a := range n.Attr {
					if a.Key == "target" {
						hasTarget = true
					}
					if a.Key == "rel" {
						rel = a.Val
					}
				}
				if hasTarget && !strings.Contains(rel, "noopener") {
					t.Errorf("%s: 带 target 的链接缺 noopener：%q", name, out)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
}

func TestSanitizeHTML_已知绕过载荷_输出重新解析仍在白名单内(t *testing.T) {
	for _, p := range bypassPayloads {
		t.Run(p.name, func(t *testing.T) {
			out, _ := SanitizeHTML(p.in)
			assertTreeAllowed(t, p.name, out)
			// 幂等：再净化一次不应再有变化，否则「写入时净化、读出时再净化」会得到两种结果。
			again, _ := SanitizeHTML(out)
			if again != out {
				t.Errorf("二次净化不幂等：\n一次 %q\n二次 %q", out, again)
			}
		})
	}
}
