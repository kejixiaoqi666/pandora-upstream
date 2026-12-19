package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 心跳接收端：单独一个公开应用（私有应用收不到生产机发来的请求）。只认 /hb/<令牌>：
//   POST status=ok|alert&problems=<条数>  记下这一次（生产 healthcheck.sh 每轮发）；可选 maint=<变更种类>（变更标记没到期时）、
//        gate=ok|hold|bad 与 gate_server=<服务器 id,…>、gate_count=<总台数>（节点轮次进行中时）、errs=<报错标签,…>（有新出现或变多的报错时），
//        upgrade=<单元名>,<版本>,<结局>（24 小时内的面板升级结果）、freeze=<种类>,<版本>,<冻结号>（面板发布冻结中）、
//        digest=<12 位十六进制>（alert 时问题集合的摘要，不含原文），
//        见 panel/deploy/healthcheck.sh
//   GET                                   回最后一次（监控应用每分钟读；从没收到过回 {"received_at":"0001-…"}）
// 节点放量时探测站经升过的节点真连（/hb/<令牌>/watch 与 /hb/<令牌>/nodes），见 probelog.go。
// 令牌不对、别的路径一律 404，不回任何提示。

// 心跳里可选字段的形状：变更种类是短小写词（panel、node-wave），服务器 id 逗号分隔。
// healthcheck.sh 只发前 5 个 id（旧探测站只收 200 字符）、超过 5 台另带 gate_count；这里照收至多约 100 个 UUID，
// 是给还没升级的面板机（发全部 id）留的：暂停或判坏几十台照样收下心跳，存时也截成前 5 个加总数
var (
	beatWord  = regexp.MustCompile(`^[a-z-]{0,20}$`)
	beatIDs   = regexp.MustCompile(`^[0-9A-Za-z_,-]*$`) // 另限 4000 字符（Go 正则的重复次数至多 1000）
	beatCount = regexp.MustCompile(`^([0-9]{1,5})?$`)
	// 报错标签：err-<12 位十六进制>，逗号分隔，至多 20 个（healthcheck.sh 只发这么多）
	beatErrs = regexp.MustCompile(`^(err-[0-9a-f]{12}(,err-[0-9a-f]{12}){0,19})?$`)
	// round 是 24 小时内收轮的节点端版本（v 开头）
	beatRound = regexp.MustCompile(`^(v[0-9A-Za-z._-]{1,40})?$`)
	// progress 是轮次进度：<节点端版本>,<第几步>,<这一步绿了几分钟>,<下一步到点的 epoch 秒，可空>
	beatProgress = regexp.MustCompile(`^(v[0-9A-Za-z._-]{1,40},[0-4],[0-9]{1,5},[0-9]{0,11})?$`)
	// upgrade 是 24 小时内面板升级或回滚的结果：<单元名>,<版本>,<结局>；freeze 是发布冻结：<种类>,<版本>,<冻结号>（与 healthcheck.sh 同形）
	beatUpgrade = regexp.MustCompile(`^([A-Za-z0-9-]{1,60},[0-9A-Za-z._-]{1,40},[a-z-]{1,20})?$`)
	beatFreeze  = regexp.MustCompile(`^([a-z-]{1,20},[0-9A-Za-z._-]{1,40},[A-Za-z0-9-]{1,60})?$`)
	beatDigest  = regexp.MustCompile(`^([0-9a-f]{12})?$`)
)

type hbServer struct {
	token string
	path  string
	now   func() time.Time
	mu    sync.Mutex
	last  beat
	probe probeLog // 节点真连：要测的名单与最近的结果（probelog.go）
}

func newHBServer(token, dir string) *hbServer {
	s := &hbServer{token: token, path: filepath.Join(dir, "heartbeat.json"), now: time.Now}
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, &s.last)
	}
	s.probe.load(filepath.Join(dir, "probes.json"))
	return s
}

func (s *hbServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	got, ok := strings.CutPrefix(r.URL.Path, "/hb/")
	got, sub, _ := strings.Cut(got, "/")
	if !ok || !tokenOK(got, s.token) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch sub {
	case "":
	case "watch", "nodes":
		s.serveProbe(w, r, sub)
		return
	default:
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		b := s.last
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b)
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		status := r.PostForm.Get("status")
		n, err := strconv.Atoi(r.PostForm.Get("problems"))
		maint, gate, gateServer := r.PostForm.Get("maint"), r.PostForm.Get("gate"), r.PostForm.Get("gate_server")
		errs, round, progress := r.PostForm.Get("errs"), r.PostForm.Get("round"), r.PostForm.Get("progress")
		upgrade, freeze, gateCount := r.PostForm.Get("upgrade"), r.PostForm.Get("freeze"), r.PostForm.Get("gate_count")
		digest := r.PostForm.Get("digest")
		if (status != "ok" && status != "alert") || err != nil || n < 0 || n > 10000 ||
			!beatWord.MatchString(maint) || (gate != "" && gate != "ok" && gate != "hold" && gate != "bad") || !beatIDs.MatchString(gateServer) || len(gateServer) > 4000 || !beatCount.MatchString(gateCount) ||
			!beatErrs.MatchString(errs) || !beatRound.MatchString(round) || !beatProgress.MatchString(progress) ||
			!beatUpgrade.MatchString(upgrade) || !beatFreeze.MatchString(freeze) || !beatDigest.MatchString(digest) {
			http.Error(w, "bad heartbeat", http.StatusBadRequest)
			return
		}
		gc, _ := strconv.Atoi(gateCount)
		// 只存前 5 个加总数：监控端回读心跳至多 4096 字节，整串几十台存下去会读不全
		if ids := strings.Split(gateServer, ","); len(ids) > 5 {
			gc, gateServer = max(gc, len(ids)), strings.Join(ids[:5], ",")
		}
		s.mu.Lock()
		s.last = beat{ReceivedAt: s.now().UTC(), Status: status, Problems: n, Maint: maint, Gate: gate, GateServer: gateServer, GateCount: gc, Errs: errs, Round: round, Progress: progress,
			Rechecking: gate == "hold" && gateServer != "" && !strings.Contains(gateServer, ",") && gc <= 1 && r.PostForm.Get("gate_recheck") == "1",
			GateOnly:   (gate == "hold" || gate == "bad") && n == 1 && r.PostForm.Get("gate_only") == "1",
			Upgrade:    upgrade, Freeze: freeze, Digest: digest}
		if samples := r.PostForm.Get("samples"); len(samples) <= 1680 && sampleList.MatchString(samples) {
			s.last.Samples = samples
		}
		b, _ := json.Marshal(s.last)
		s.mu.Unlock()
		if err := os.WriteFile(s.path, b, 0o600); err != nil {
			log.Printf("心跳写盘失败：%v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func runHB() error {
	token := env("WATCH_HEARTBEAT_TOKEN")
	if len(token) < 32 {
		return errors.New("没有 WATCH_HEARTBEAT_TOKEN（至少 32 字节）")
	}
	dir := env("AMP_DEPLOYMENT_DATA_DIRECTORY")
	if dir == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	port := env("PORT")
	if port == "" {
		port = "8081"
	}
	srv := &http.Server{Addr: "0.0.0.0:" + port, Handler: newHBServer(token, dir), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Printf("心跳接收端启动")
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
