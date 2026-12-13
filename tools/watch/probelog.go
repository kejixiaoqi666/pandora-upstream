package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 节点放量时经升过的节点真连（xiaobai 12-10 定）。都挂在心跳接收端（公开应用，同一个令牌）：
//   POST /hb/<令牌>/watch  until=<epoch 秒>&nodes=<节点名，一行一个>  面板机的 node-round.sh 每分钟报一次「到 until 之前测这些」
//   GET  /hb/<令牌>/watch  {"until":…,"nodes":[…]}                    监控应用每分钟读，到期前每 2 分钟测一轮这些节点
//   POST /hb/<令牌>/nodes  results=<名字\tepoch\tok|fail，一行一个>      监控应用每测一轮（平时 30 分钟一轮也报）报上来
//   GET  /hb/<令牌>/nodes  同样的 TSV，每个节点最近 3 小时、至多 40 条    node-round.sh 读，判「升前通、升后连续两次不通」
// 名字是去掉协议前缀（「[vless]」）后的订阅线路名；面板机按 node-round.sh 的 PROBE_NAMES_SQL 从库里算出同样的名字
// （显示名优先，落地服务器上的内部链路节点换成经它的成员线路），改了订阅的名字规则要一起看那里。

const (
	probeKeep    = 3 * time.Hour
	probeKeepMax = 40
	probeBodyMax = 256 << 10
)

var protoPrefix = regexp.MustCompile(`^\[[^\]]*\]`)

// probeName 把订阅里的节点名还原成库里的名字：去掉开头的协议前缀。
func probeName(s string) string { return protoPrefix.ReplaceAllString(s, "") }

type probePoint struct {
	At time.Time `json:"at"`
	OK bool      `json:"ok"`
}

type probeLog struct {
	path     string
	excluded []string
	scopeAt  time.Time
	Until    time.Time               `json:"until"`
	Nodes    []string                `json:"nodes"`
	Results  map[string][]probePoint `json:"results"`
}

func (l *probeLog) load(path string) {
	l.path = path
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, l)
	}
	if l.Results == nil {
		l.Results = map[string][]probePoint{}
	}
}

func (l *probeLog) save() {
	if l.path == "" {
		return
	}
	b, _ := json.Marshal(l)
	if err := os.WriteFile(l.path, b, 0o600); err != nil {
		log.Printf("节点真连记录写盘失败：%v", err)
	}
}

// add 记一条结果，丢掉 3 小时前的，每个节点至多留 40 条。
func (l *probeLog) add(name string, p probePoint, now time.Time) {
	ps := append(l.Results[name], p)
	sort.Slice(ps, func(i, j int) bool { return ps[i].At.Before(ps[j].At) })
	i := 0
	for i < len(ps) && (now.Sub(ps[i].At) > probeKeep || len(ps)-i > probeKeepMax) {
		i++
	}
	l.Results[name] = ps[i:]
}

func lines(s string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		if t := strings.TrimSpace(sc.Text()); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (s *hbServer) serveProbe(w http.ResponseWriter, r *http.Request, sub string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	switch {
	case r.Method == http.MethodGet && sub == "watch":
		nodes := s.probe.Nodes
		if !now.Before(s.probe.Until) {
			nodes = nil
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"until": s.probe.Until.Unix(), "nodes": nodes})
	case r.Method == http.MethodGet && sub == "nodes":
		w.Header().Set("Content-Type", "text/tab-separated-values; charset=utf-8")
		// 排除只在升前查询时返回，不写入真连历史，也不影响旧客户端。
		if r.URL.Query().Get("scope") == "1" && now.Sub(s.probe.scopeAt) <= 6*time.Minute {
			for _, name := range s.probe.excluded {
				fmt.Fprintf(w, "%s\t%d\texcluded\n", name, s.probe.scopeAt.Unix())
			}
		}
		names := make([]string, 0, len(s.probe.Results))
		for n := range s.probe.Results {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			for _, p := range s.probe.Results[n] {
				if now.Sub(p.At) <= probeKeep {
					res := "fail"
					if p.OK {
						res = "ok"
					}
					fmt.Fprintf(w, "%s\t%d\t%s\n", n, p.At.Unix(), res)
				}
			}
		}
	case r.Method == http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, probeBodyMax)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if sub == "watch" {
			until, err := strconv.ParseInt(r.PostForm.Get("until"), 10, 64)
			names := lines(r.PostForm.Get("nodes"))
			if err != nil || until <= 0 || len(names) > 500 {
				http.Error(w, "bad watch", http.StatusBadRequest)
				return
			}
			// 至多看 1 小时之后：面板机每分钟续一次，停了就自己过期
			u := time.Unix(until, 0).UTC()
			if u.After(now.Add(time.Hour)) {
				u = now.Add(time.Hour)
			}
			s.probe.Until, s.probe.Nodes = u, names
		} else {
			for _, ln := range lines(r.PostForm.Get("results")) {
				f := strings.Split(ln, "\t")
				at, err := strconv.ParseInt(f[min(1, len(f)-1)], 10, 64)
				if len(f) != 3 || err != nil || (f[2] != "ok" && f[2] != "fail") || len(f[0]) > 200 {
					http.Error(w, "bad results", http.StatusBadRequest)
					return
				}
				s.probe.add(f[0], probePoint{At: time.Unix(at, 0).UTC(), OK: f[2] == "ok"}, now)
			}
			// 旧版或普通巡检不带排除项，也要撤销上一批的豁免。
			s.probe.excluded = lines(r.PostForm.Get("excluded"))
			s.probe.scopeAt = now
		}
		s.probe.save()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// watchList 读面板机报来的要测的节点名（到期了是空）。
func (p *prober) watchList(ctx context.Context) ([]string, error) {
	resp, body, err := p.get(ctx, p.cfg.HeartbeatBase+"/hb/"+p.cfg.HeartbeatToken+"/watch", false, probeBodyMax)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("回 %d", resp.StatusCode)
	}
	var v struct {
		Nodes []string `json:"nodes"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	return v.Nodes, nil
}

// reportProbes 把一轮真连的结果报给心跳接收端（名字去掉协议前缀）；报不上只记日志。
func (p *prober) reportProbes(ctx context.Context, got map[string]string, at time.Time, watched ...string) {
	if p.cfg.HeartbeatBase == "" || len(got) == 0 {
		return
	}
	var b strings.Builder
	for name, msg := range got {
		res := "ok"
		if msg != "" {
			res = "fail"
		}
		fmt.Fprintf(&b, "%s\t%d\t%s\n", strings.ReplaceAll(probeName(name), "\t", " "), at.Unix(), res)
	}
	form := url.Values{"results": {b.String()}}
	if len(watched) > 0 {
		var excluded []string
		for _, name := range watched {
			// 只认配置明确排除的名字，订阅缺项或协议前缀不匹配不能推断为排除。
			if nodeMatches(name, p.cfg.NodeExclude) && !strings.ContainsAny(name, "\t\r\n") {
				excluded = append(excluded, name)
			}
		}
		form.Set("excluded", strings.Join(excluded, "\n"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.HeartbeatBase+"/hb/"+p.cfg.HeartbeatToken+"/nodes", strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	resp, err := p.client.Do(req)
	if err != nil {
		log.Printf("节点真连结果没报上去：%s", errText(err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		log.Printf("节点真连结果没报上去：回 %d", resp.StatusCode)
	}
}

// pickWatched 从订阅里的节点挑出名单上的（按去掉协议前缀后的名字比）；没过 node_include / node_exclude 的不测
// （从探测站这个位置本来就连不到的线路，升级后连不通不算故障）。
func (c *Config) pickWatched(all []map[string]any, names []string) []map[string]any {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var out []map[string]any
	for _, px := range all {
		if name, _ := px["name"].(string); want[probeName(name)] && c.wantNode(name) {
			out = append(out, px)
		}
	}
	return out
}
