package main

import (
	"encoding/json"
	"html/template"
	"net/http"
	"time"
)

// 状态页（应用部署成私有，只有 Box 的主人登录 Amp 后能打开）：/ 是给人看的表，/status.json 给值班线程每天早上读。

func (m *monitor) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", m.page)
	mux.HandleFunc("GET /status.json", m.statusJSON)
	return mux
}

type statusRow struct {
	Key       string    `json:"check"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Since     time.Time `json:"since"`
	Message   string    `json:"message"`
	CheckedAt time.Time `json:"checked_at"`
	Fails24h  int       `json:"failures_24h"`
}

type statusDoc struct {
	At      time.Time   `json:"at"`
	Down    int         `json:"down"`
	Pending int         `json:"undelivered_alerts"`
	Checks  []statusRow `json:"checks"`
	Events  []change    `json:"events"`
}

func (m *monitor) snapshot() statusDoc {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	doc := statusDoc{At: now.UTC(), Down: m.st.downCount(), Pending: len(m.st.Outbox)}
	for _, r := range m.st.sorted() {
		doc.Checks = append(doc.Checks, statusRow{
			Key: r.Key, Kind: r.Kind, Name: r.Name, State: r.State, Since: r.Since,
			Message: r.Message, CheckedAt: r.CheckedAt, Fails24h: len(prune(r.Failures, now)),
		})
	}
	for i := len(m.st.Events) - 1; i >= 0 && len(doc.Events) < 50; i-- {
		e := m.st.Events[i]
		if e.Kind == "hook" && e.Check != alertHookKey && e.Check != fallbackHookKey {
			continue
		}
		doc.Events = append(doc.Events, e)
	}
	return doc
}

func (m *monitor) statusJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.snapshot())
}

var pageTmpl = template.Must(template.New("page").Funcs(template.FuncMap{
	"t": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.In(shanghai).Format("01-02 15:04")
	},
	"label": func(s string) string {
		switch s {
		case stateDown:
			return "异常"
		case stateOK:
			return "正常"
		}
		return "待定"
	},
}).Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="60"><title>pandora 外部探测</title>
<style>
body{font:14px/1.5 system-ui,-apple-system,"PingFang SC",sans-serif;margin:0;padding:16px;color:#1f2328;background:#f6f8fa}
h1{font-size:18px;margin:0 0 4px}.sub{color:#59636e;margin-bottom:16px}
table{border-collapse:collapse;width:100%;background:#fff;border:1px solid #d1d9e0;border-radius:6px;overflow:hidden}
th,td{text-align:left;padding:6px 10px;border-bottom:1px solid #eef1f4;vertical-align:top}th{background:#f6f8fa;font-weight:600}
.s{display:inline-block;min-width:3em;padding:0 6px;border-radius:10px;font-size:12px;text-align:center}
.down{background:#ffebe9;color:#cf222e}.ok{background:#dafbe1;color:#1a7f37}.unknown{background:#eef1f4;color:#59636e}
h2{font-size:15px;margin:20px 0 8px}.m{color:#59636e;word-break:break-all}
</style></head><body>
<h1>{{if .Down}}{{.Down}} 项异常{{else}}全部正常{{end}}</h1>
<div class="sub">更新于 {{t .At}}（北京时间），页面每分钟自动刷新{{if .Pending}}；{{.Pending}} 条告警还没推送成功{{end}}</div>
<table><tr><th>状态</th><th>检查</th><th>说明</th><th>从</th><th>24 小时失败</th><th>最近一次</th></tr>
{{range .Checks}}<tr><td><span class="s {{.State}}">{{label .State}}</span></td><td>{{.Name}}</td><td class="m">{{.Message}}</td><td>{{t .Since}}</td><td>{{.Fails24h}}</td><td>{{t .CheckedAt}}</td></tr>
{{end}}</table>
<h2>最近的变化</h2>
<table><tr><th>时间</th><th>检查</th><th>变成</th><th>说明</th></tr>
{{range .Events}}<tr><td>{{t .Since}}</td><td>{{.Name}}</td><td><span class="s {{.State}}">{{label .State}}</span></td><td class="m">{{.Message}}</td></tr>
{{else}}<tr><td colspan="4" class="m">还没有变化</td></tr>{{end}}</table>
</body></html>`))

var shanghai = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return l
	}
	return time.FixedZone("CST", 8*3600)
}()

func (m *monitor) page(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = pageTmpl.Execute(w, m.snapshot())
}
