package handler

import (
	"bytes"
	"html/template"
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
}

func renderImportPage(v service.ImportView, nonce string) ([]byte, error) {
	d := importData{ImportView: v, Nonce: nonce, UsedText: render.FormatBytes(v.Used)}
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
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'nonce-{{.Nonce}}'; script-src 'nonce-{{.Nonce}}'; connect-src 'self'; base-uri 'none'; form-action 'none'">
<title>{{.SiteName}} · 导入订阅</title>
<style nonce="{{.Nonce}}">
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
</style>
</head>
<body>
<main>
<h1>{{if .Label}}{{.Label}}{{else}}{{.SiteName}}{{end}}</h1>
<div class="sub">{{.PlanName}}</div>
<section class="card">
{{if .HasTotal}}<div class="row"><span>已用 {{.UsedText}} / {{.TotalTxt}}</span><span>{{if .Pending}}{{.ExpireText}}{{else}}到期 {{.ExpireText}}{{end}}</span></div><div class="bar"><i data-pct="{{.Percent}}" id="pct"></i></div>
{{else}}<div class="row"><span>已用 {{.UsedText}}，不限量</span><span>{{if .Pending}}{{.ExpireText}}{{else}}到期 {{.ExpireText}}{{end}}</span></div>{{end}}
{{if .Expired}}<div class="warn">订阅已到期，续费后原链接自动恢复。{{if .RenewURL}} <a href="{{.RenewURL}}">去续费</a>{{end}}</div>{{end}}
</section>
<section class="card">
<h2>1. 选择你的设备</h2>
<div class="tabs" id="devices"></div>
<h2>2. 选一个 App，一键导入</h2>
<div id="apps"></div>
<div class="tip" id="store"></div>
</section>
<section class="card">
<h2>或者复制订阅链接，手动添加</h2>
<div class="link"><input id="url" readonly value="{{.Link}}"><button class="btn" id="copy" type="button">复制</button></div>
<div class="tip">链接等于你的账号凭据，请不要发给别人。</div>
{{if .ShortlinkURL}}<div class="tip">一键导入失败、或 App 提示链接无法识别？先点上面的「复制」，再 <a href="{{.ShortlinkURL}}" target="_blank" rel="noopener noreferrer">打开短链转换</a>，把链接粘进去生成短链，用短链在 App 里添加试试。</div>{{end}}
</section>
</main>
<script nonce="{{.Nonce}}">
(function(){
var root=document.documentElement,link=root.dataset.link,name=root.dataset.name;
var enc=encodeURIComponent;
var APP={
 'clash-verge':{n:'Clash Verge',note:'最常用',go:function(u,m){return 'clash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'clash-meta-android':{n:'Clash Meta for Android',note:'最常用',go:function(u,m){return 'clash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'clash-mi':{n:'Clash Mi',note:'各平台通用',go:function(u,m,k){return (k==='ios'?'clashmi':'clash')+'://install-config?url='+enc(u)+'&name='+enc(m)}},
 'shadowrocket':{n:'Shadowrocket',note:'小火箭，最常用',go:function(u,m){return 'shadowrocket://add/sub://'+btoa(u)+'?remark='+enc(m)}},
 'stash':{n:'Stash',note:'界面简单',go:function(u,m){return 'stash://install-config?url='+enc(u)+'&name='+enc(m)}},
 'nextin':{n:'星拓 Nextin',note:'',go:function(u){return 'nextin://install-config?url='+enc(u)}},
 'hiddify':{n:'Hiddify',note:'一键连接',go:function(u,m){return 'hiddify://import/'+u+'#'+enc(m)}},
 'sing-box':{n:'sing-box',note:'',go:function(u,m){return 'sing-box://import-remote-profile?url='+enc(u)+'#'+enc(m)}}
};
var DEV=[
 {k:'ios',n:'iPhone / iPad',apps:['shadowrocket','stash','clash-mi','nextin','sing-box'],store:'在 App Store 搜索对应名称下载。'},
 {k:'android',n:'安卓手机',apps:['clash-meta-android','clash-mi','hiddify','sing-box'],store:'在应用商店或 App 官网下载。'},
 {k:'mac',n:'Mac',apps:['clash-verge','clash-mi','hiddify','stash','nextin','sing-box'],notes:{nextin:'只支持 M 系列芯片的 Mac'},store:'到 App 官网下载（Stash、星拓在 App Store）。'},
 {k:'windows',n:'Windows',apps:['clash-verge','clash-mi','hiddify','sing-box'],store:'到 App 官网下载。'}
];
function guess(){var u=navigator.userAgent;
 if(/iPhone|iPad|iPod/.test(u)||(/Macintosh/.test(u)&&navigator.maxTouchPoints>1))return 'ios';
 if(/Android/.test(u))return 'android';if(/Windows/.test(u))return 'windows';return 'mac'}
function send(ev){try{navigator.sendBeacon(location.pathname.replace(/\/$/,'')+'/e',ev)}catch(e){}}
function copy(){var i=document.getElementById('url');i.select();
 var done=function(){var b=document.getElementById('copy');b.textContent='已复制';setTimeout(function(){b.textContent='复制'},1500);send('copy')};
 if(navigator.clipboard&&window.isSecureContext){navigator.clipboard.writeText(link).then(done,function(){document.execCommand('copy');done()})}
 else{try{document.execCommand('copy')}catch(e){}done()}}
function show(k){
 var d=DEV.filter(function(x){return x.k===k})[0],tabs=document.getElementById('devices'),box=document.getElementById('apps');
 tabs.textContent='';box.textContent='';
 DEV.forEach(function(x){var b=document.createElement('button');b.type='button';b.textContent=x.n;b.setAttribute('aria-pressed',x.k===k);b.onclick=function(){show(x.k)};tabs.appendChild(b)});
 d.apps.forEach(function(s){var a=APP[s],r=document.createElement('div');r.className='app';
  var t=document.createElement('div'),b=document.createElement('b');b.textContent=a.n;t.appendChild(b);
  var nt=(d.notes&&d.notes[s])||a.note;
  if(nt){var m=document.createElement('small');m.textContent=nt;t.appendChild(m)}
  var go=document.createElement('a');go.className='btn';go.textContent='一键导入';go.href=a.go(link,name,k);go.onclick=function(){send('open:'+s)};
  r.appendChild(t);r.appendChild(go);box.appendChild(r)});
 document.getElementById('store').textContent=d.store+' 点「一键导入」没反应，说明还没装，装好后再点；或者用下面的链接手动添加。';
}
var pb=document.getElementById("pct");if(pb)pb.style.width=pb.dataset.pct+"%";
document.getElementById("copy").onclick=copy;
show(guess());
})();
</script>
</body>
</html>
`))
