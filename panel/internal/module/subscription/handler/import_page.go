package handler

import (
	"bytes"
	"embed"
	"encoding/base64"
	"html/template"
	"io/fs"
	"strings"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/service"
)

// 订阅导入页：浏览器打开订阅链接时的页面。单文件、无外部资源（样式与脚本内联，脚本按 nonce 放行），
// 链接与名字放在 data 属性里由脚本读，脚本用 textContent 建节点，不拼 HTML。
// 一键导入的深链写法与用户端「添加到 App」（customer/screens/common/clients.ts）一致，改一边同步另一边。

type importData struct {
	service.ImportView
	Nonce    string
	UsedText string
	Percent  int
	HasTotal bool
	TotalTxt string
	// IconCSS 是各客户端官方图标（内联 data: WebP），IconKeys 是有图标的客户端键；没有的回退首字母色块
	IconCSS  template.CSS
	IconKeys []string
}

// importIcons 是客户端官方图标（96px WebP，文件名 = APP 里的键）。CSP 只放行 data: 图片，不引外部资源。
//
//go:embed importicons/*.webp
var importIcons embed.FS

var importIconCSS, importIconKeys = buildImportIcons()

func buildImportIcons() (template.CSS, []string) {
	entries, err := fs.ReadDir(importIcons, "importicons")
	if err != nil {
		panic(err)
	}
	var css strings.Builder
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		raw, err := importIcons.ReadFile("importicons/" + e.Name())
		if err != nil {
			panic(err)
		}
		k := strings.TrimSuffix(e.Name(), ".webp")
		keys = append(keys, k)
		css.WriteString(".av.ic-" + k + "{background:url(data:image/webp;base64," + base64.StdEncoding.EncodeToString(raw) + ") center/cover}")
	}
	return template.CSS(css.String()), keys //nolint:gosec // 内容来自编译期嵌入的图标文件，不含用户输入
}

func renderImportPage(v service.ImportView, nonce string) ([]byte, error) {
	d := importData{ImportView: v, Nonce: nonce, UsedText: render.FormatBytes(v.Used), IconCSS: importIconCSS, IconKeys: importIconKeys}
	if v.Total > 0 {
		d.HasTotal = true
		d.TotalTxt = render.FormatBytes(v.Total)
		p := int(v.Used * 100 / v.Total)
		d.Percent = min(max(p, 0), 100)
	}
	var b bytes.Buffer
	if err := importTmpl.Execute(&b, d); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// wantsImportPage 判断是不是人用浏览器在打开链接：没指定格式，且是浏览器的导航请求。
// 订阅客户端的 UA 认得出的一律不算（它们要的是配置文件）。
func wantsImportPage(accept, ua, fetchDest, fetchMode string) bool {
	if fetchDest == "document" && fetchMode == "navigate" {
		return render.UAFamily(ua) == "other"
	}
	return strings.Contains(accept, "text/html") && strings.HasPrefix(ua, "Mozilla/") && render.UAFamily(ua) == "other"
}

// importDevice 按 UA 猜设备，和用户端的 detectDevice 同口径。
func importDevice(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"), strings.Contains(ua, "iPod"):
		return "ios"
	case strings.Contains(ua, "Android"):
		return "android"
	case strings.Contains(ua, "Windows"):
		return "windows"
	case strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Mac OS"):
		return "mac"
	}
	return "other"
}

var importTmpl = template.Must(template.New("import").Parse(`<!doctype html>
<html lang="zh-CN" data-link="{{.Link}}" data-name="{{.ProfileName}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'nonce-{{.Nonce}}'; script-src 'nonce-{{.Nonce}}'; connect-src 'self'; base-uri 'none'; form-action 'none'">
<title>{{.SiteName}} · 导入订阅</title>
<style nonce="{{.Nonce}}">
{{.IconCSS}}
:root{--bg:#f5f6f8;--card:#fff;--ink:#16181d;--sub:#6b7280;--line:#e5e7eb;--brand:#2563eb;--brand-ink:#fff;--warn:#b45309;--warn-bg:#fef3c7}
@media(prefers-color-scheme:dark){:root{--bg:#0f1115;--card:#171a21;--ink:#e8eaed;--sub:#9aa1ac;--line:#262b35;--brand:#3b82f6;--warn:#fbbf24;--warn-bg:#3a2f12}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.5 system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}
main{max-width:560px;margin:0 auto;padding:20px 16px 40px}
h1{font-size:20px;margin:8px 0 2px}
.sub{color:var(--sub);font-size:13px}
.card{background:var(--card);border:1px solid var(--line);border-radius:14px;padding:16px;margin-top:14px}
.card h2{font-size:14px;margin:0 0 10px}
.bar{height:8px;background:var(--line);border-radius:99px;overflow:hidden;margin:8px 0 6px}
.bar i{display:block;height:100%;background:var(--brand);border-radius:99px}
.row{display:flex;justify-content:space-between;gap:12px;font-size:13px;color:var(--sub)}
.warn{background:var(--warn-bg);color:var(--warn);border-radius:10px;padding:10px 12px;margin-top:12px;font-size:13px}
.warn a{color:inherit;font-weight:600}
.tabs{display:flex;gap:6px;flex-wrap:wrap;margin-bottom:12px}
.tabs button{border:1px solid var(--line);background:none;color:var(--ink);border-radius:99px;padding:6px 12px;font:inherit;font-size:13px;cursor:pointer}
.tabs button[aria-pressed=true]{background:var(--brand);border-color:var(--brand);color:var(--brand-ink)}
.app{display:flex;align-items:center;justify-content:space-between;gap:10px;padding:10px 0;border-top:1px solid var(--line)}
.app:first-of-type{border-top:0}
.app b{display:block;font-size:14px}
.app small{color:var(--sub);font-size:12px}
.btn{border:0;background:var(--brand);color:var(--brand-ink);border-radius:9px;padding:8px 14px;font:inherit;font-size:13px;font-weight:600;cursor:pointer;text-decoration:none;white-space:nowrap}
.btn.ghost{background:none;color:var(--brand);border:1px solid var(--line)}
.link{display:flex;gap:8px}
.link input{flex:1;min-width:0;border:1px solid var(--line);background:var(--bg);color:var(--ink);border-radius:9px;padding:8px 10px;font:12px ui-monospace,Consolas,monospace}
.tip{color:var(--sub);font-size:12px;margin-top:10px}
.tip a{color:var(--brand);font-weight:600}
.defs{position:absolute;width:0;height:0;overflow:hidden}
.i{width:16px;height:16px;flex:none;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round;vertical-align:-3px}
.card h2{display:flex;align-items:center;gap:6px}
.card h2 .i{color:var(--brand)}
.tabs button,.btn{display:inline-flex;align-items:center;gap:6px}
.meta{display:flex;align-items:center;gap:12px;min-width:0}
.av{width:38px;height:38px;border-radius:11px;display:grid;place-items:center;flex:none;color:#fff;font-weight:700;font-size:16px}
.av.c0{background:#2563eb}.av.c1{background:#7c3aed}.av.c2{background:#059669}.av.c3{background:#ea580c}.av.c4{background:#db2777}.av.c5{background:#0891b2}.av.c6{background:#ca8a04}.av.c7{background:#475569}
.tip .i{width:14px;height:14px;margin-right:4px}
.tip a .i{margin:0 2px 0 0}
.tg{display:flex;align-items:center;justify-content:space-between;gap:12px}
.tg b{display:block;font-size:14px}
.tg small{color:var(--sub);font-size:12px}
.av.tgc{background:#229ed9}
.av .i{width:20px;height:20px;stroke-width:2.2}
</style>
</head>
<body>
<svg class="defs" aria-hidden="true">
<symbol id="i-phone" viewBox="0 0 24 24"><rect x="7" y="2" width="10" height="20" rx="2"/><path d="M11 18h2"/></symbol>
<symbol id="i-laptop" viewBox="0 0 24 24"><rect x="4" y="5" width="16" height="11" rx="1.5"/><path d="M2 19h20"/></symbol>
<symbol id="i-monitor" viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="12" rx="1.5"/><path d="M8 20h8M12 16v4"/></symbol>
<symbol id="i-grid" viewBox="0 0 24 24"><rect x="4" y="4" width="6" height="6" rx="1.5"/><rect x="14" y="4" width="6" height="6" rx="1.5"/><rect x="4" y="14" width="6" height="6" rx="1.5"/><rect x="14" y="14" width="6" height="6" rx="1.5"/></symbol>
<symbol id="i-link" viewBox="0 0 24 24"><path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/></symbol>
<symbol id="i-copy" viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M15 9V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h3"/></symbol>
<symbol id="i-check" viewBox="0 0 24 24"><path d="M5 12l5 5 9-10"/></symbol>
<symbol id="i-down" viewBox="0 0 24 24"><path d="M12 4v11M7 10l5 5 5-5M5 20h14"/></symbol>
<symbol id="i-lock" viewBox="0 0 24 24"><rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/></symbol>
<symbol id="i-swap" viewBox="0 0 24 24"><path d="M4 8h13l-3-3M20 16H7l3 3"/></symbol>
<symbol id="i-send" viewBox="0 0 24 24"><path d="M21 3 3 10.5l7 2.5 2.5 7z"/><path d="M10 13l4-4"/></symbol>
</svg>
<main>
<h1>{{if .Label}}{{.Label}}{{else}}{{.SiteName}}{{end}}</h1>
<div class="sub">{{.PlanName}}</div>
<section class="card">
{{if .HasTotal}}<div class="row"><span>已用 {{.UsedText}} / {{.TotalTxt}}</span><span>{{if .Pending}}{{.ExpireText}}{{else}}到期 {{.ExpireText}}{{end}}</span></div><div class="bar"><i data-pct="{{.Percent}}" id="pct"></i></div>
{{else}}<div class="row"><span>已用 {{.UsedText}}，不限量</span><span>{{if .Pending}}{{.ExpireText}}{{else}}到期 {{.ExpireText}}{{end}}</span></div>{{end}}
{{if .Expired}}<div class="warn">订阅已到期，续费后原链接自动恢复。{{if .RenewURL}} <a href="{{.RenewURL}}">去续费</a>{{end}}</div>{{end}}
</section>
<section class="card">
<h2><svg class="i" aria-hidden="true"><use href="#i-phone"/></svg>1. 选择你的设备</h2>
<div class="tabs" id="devices"></div>
<h2><svg class="i" aria-hidden="true"><use href="#i-grid"/></svg>2. 选一个 App，一键导入</h2>
<div id="apps"></div>
<div class="tip" id="store"></div>
<div class="warn" id="miss" role="status" hidden></div>
</section>
<section class="card">
<h2><svg class="i" aria-hidden="true"><use href="#i-link"/></svg>或者复制订阅链接，手动添加</h2>
<div class="link"><input id="url" readonly value="{{.Link}}"><button class="btn" id="copy" type="button"><svg class="i" aria-hidden="true"><use id="copyi" href="#i-copy"/></svg><span id="copyt">复制</span></button></div>
<div class="tip"><svg class="i" aria-hidden="true"><use href="#i-lock"/></svg>链接等于你的账号凭据，请不要发给别人。</div>
{{if .ShortlinkURL}}<div class="tip"><svg class="i" aria-hidden="true"><use href="#i-swap"/></svg>一键导入失败、或 App 提示链接无法识别？先点上面的「复制」，再 <a href="{{.ShortlinkURL}}" target="_blank" rel="noopener noreferrer"><svg class="i" aria-hidden="true"><use href="#i-link"/></svg>打开短链转换</a>，把链接粘进去生成短链，用短链在 App 里添加试试。</div>{{end}}
</section>
{{if .TelegramURL}}<section class="card tg"><div class="meta"><span class="av tgc" aria-hidden="true"><svg class="i"><use href="#i-send"/></svg></span><div><b>加入 Telegram 群</b><small>通知、教程和答疑都在群里</small></div></div><a class="btn" id="tg" href="{{.TelegramURL}}" target="_blank" rel="noopener noreferrer"><svg class="i" aria-hidden="true"><use href="#i-send"/></svg>一键加入</a></section>{{end}}
</main>
<script nonce="{{.Nonce}}">
(function(){
var root=document.documentElement,link=root.dataset.link,name=root.dataset.name;
var enc=encodeURIComponent;
var APP={
 'clash-verge':{n:'Clash Verge',note:'最常用',go:function(u,m){return 'clash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'clash-meta-android':{n:'Clash Meta for Android',note:'最常用',go:function(u,m){return 'clash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'clash-mi':{n:'Clash Mi',note:'各平台通用',as:'6744321968',go:function(u,m,k){return (k==='ios'?'clashmi':'clash')+'://install-config?url='+enc(u)+'&name='+enc(m)}},
 'shadowrocket':{n:'Shadowrocket',note:'小火箭，最常用',as:'932747118',go:function(u,m){return 'shadowrocket://add/sub://'+btoa(u)+'?remark='+enc(m)}},
 'stash':{n:'Stash',note:'界面简单',as:'1596063349',go:function(u,m){return 'stash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'nextin':{n:'星拓 Nextin',note:'',as:'6754002454',go:function(u){return 'nextin://install-config?url='+enc(u)}},
 'hiddify':{n:'Hiddify',note:'一键连接',go:function(u,m){return 'hiddify://import/'+u+'#'+enc(m)}},
 'sing-box':{n:'sing-box',note:'',go:function(u,m){return 'sing-box://import-remote-profile?url='+enc(u)+'#'+enc(m)}}
};
var DEV=[
 {k:'ios',ic:'phone',n:'iPhone / iPad',apps:['shadowrocket','stash','clash-mi','nextin','sing-box'],store:'在 App Store 搜索对应名称下载。'},
 {k:'android',ic:'phone',n:'安卓手机',apps:['clash-meta-android','clash-mi','hiddify','sing-box'],store:'在应用商店或 App 官网下载。'},
 {k:'mac',ic:'laptop',n:'Mac',apps:['clash-verge','clash-mi','hiddify','stash','nextin','sing-box'],notes:{nextin:'只支持 M 系列芯片的 Mac'},store:'到 App 官网下载（Stash、星拓在 App Store）。'},
 {k:'windows',ic:'monitor',n:'Windows',apps:['clash-verge','clash-mi','hiddify','sing-box'],store:'到 App 官网下载。'}
];
function guess(){var u=navigator.userAgent;
 if(/iPhone|iPad|iPod/.test(u)||(/Macintosh/.test(u)&&navigator.maxTouchPoints>1))return 'ios';
 if(/Android/.test(u))return 'android';if(/Windows/.test(u))return 'windows';return 'mac'}
var NS='http://www.w3.org/2000/svg';
function ic(id){var s=document.createElementNS(NS,'svg'),u=document.createElementNS(NS,'use');s.setAttribute('class','i');s.setAttribute('aria-hidden','true');u.setAttribute('href','#i-'+id);s.appendChild(u);return s}
var KEYS=Object.keys(APP),ICO={{.IconKeys}};
function send(ev){try{navigator.sendBeacon(location.pathname.replace(/\/$/,'')+'/e',ev)}catch(e){}}
function copy(){var i=document.getElementById('url');i.select();
 var done=function(){var t=document.getElementById('copyt'),u=document.getElementById('copyi');t.textContent='已复制';u.setAttribute('href','#i-check');setTimeout(function(){t.textContent='复制';u.setAttribute('href','#i-copy')},1500);send('copy')};
 if(navigator.clipboard&&window.isSecureContext){navigator.clipboard.writeText(link).then(done,function(){document.execCommand('copy');done()})}
 else{try{document.execCommand('copy')}catch(e){}done()}}
// 自定义协议没有 App 认领时：iOS Safari 弹「网址无效」，其他浏览器什么都不发生。
// 页面在 2 秒内没有切到后台（App 没被拉起），就在列表下面说清楚没装、去哪装。
var timer=0;
function unwatch(){if(timer){clearTimeout(timer);timer=0}}
window.addEventListener('pagehide',unwatch); // 不听 blur：iOS 弹「网址无效」时也会 blur，会把提示吞掉
document.addEventListener('visibilitychange',function(){if(document.hidden)unwatch()});
function watch(a,k){unwatch();var box=document.getElementById('miss');box.hidden=true;
 timer=setTimeout(function(){timer=0;if(document.hidden)return;box.textContent='';
  box.appendChild(document.createTextNode('没打开 '+a.n+'？多半是这台设备还没装。'));
  if(k==='ios'&&a.as){var l=document.createElement('a');l.href='https://apps.apple.com/app/id'+a.as;l.target='_blank';l.rel='noopener noreferrer';l.textContent='去 App Store 下载 '+a.n;box.appendChild(l);box.appendChild(document.createTextNode('，'))}
  box.appendChild(document.createTextNode('装好后回到这页再点一次「一键导入」；或者复制下面的链接手动添加。'));
  box.hidden=false},2000)}
function show(k){
 unwatch();document.getElementById('miss').hidden=true;
 var d=DEV.filter(function(x){return x.k===k})[0],tabs=document.getElementById('devices'),box=document.getElementById('apps');
 tabs.textContent='';box.textContent='';
 DEV.forEach(function(x){var b=document.createElement('button');b.type='button';b.appendChild(ic(x.ic));b.appendChild(document.createTextNode(x.n));b.setAttribute('aria-pressed',x.k===k);b.onclick=function(){show(x.k)};tabs.appendChild(b)});
 d.apps.forEach(function(s){var a=APP[s],r=document.createElement('div');r.className='app';
  var mt=document.createElement('div');mt.className='meta';var av=document.createElement('span');av.setAttribute('aria-hidden','true');if(ICO.indexOf(s)>=0){av.className='av ic-'+s}else{av.className='av c'+(KEYS.indexOf(s)%8);av.textContent=a.n.charAt(0).toUpperCase()}mt.appendChild(av);
  var t=document.createElement('div'),b=document.createElement('b');b.textContent=a.n;t.appendChild(b);mt.appendChild(t);
  var nt=(d.notes&&d.notes[s])||a.note;
  if(nt){var m=document.createElement('small');m.textContent=nt;t.appendChild(m)}
  var go=document.createElement('a');go.className='btn';go.appendChild(ic('down'));go.appendChild(document.createTextNode('一键导入'));go.href=a.go(link,name,k);go.onclick=function(){send('open:'+s);watch(a,k)};
  r.appendChild(mt);r.appendChild(go);box.appendChild(r)});
 document.getElementById('store').textContent=d.store+' 点「一键导入」没反应、或提示网址无效，说明还没装这个 App，装好后再点；或者用下面的链接手动添加。';
}
var pb=document.getElementById("pct");if(pb)pb.style.width=pb.dataset.pct+"%";
document.getElementById("copy").onclick=copy;
show(guess());
})();
</script>
</body>
</html>
`))
