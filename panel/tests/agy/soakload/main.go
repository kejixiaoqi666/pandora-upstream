package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Fixture struct {
	SubPrefix  string     `json:"sub_prefix"`
	SeedTokens []string   `json:"seed_tokens"`
	Users      []UserSpec `json:"users"`
	EpayCode   string     `json:"epay_code"`
	EpayPID    string     `json:"epay_pid"`
	EpayKey    string     `json:"epay_key"`
}

type UserSpec struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	SubID    string `json:"sub_id"`
	SubToken string `json:"sub_token"`
	Role     string `json:"role"` // "auth", "refresh", "read", "write"
}

func main() {
	var (
		pubURL           = flag.String("pub", "http://127.0.0.1:21000", "public base URL")
		serveMetricsURL  = flag.String("serve-metrics", "http://127.0.0.1:21909/metrics", "serve prometheus metrics URL")
		workerMetricsURL = flag.String("worker-metrics", "http://127.0.0.1:21910/metrics", "worker prometheus metrics URL")
		servePprofURL    = flag.String("serve-pprof", "http://127.0.0.1:21606", "serve pprof base URL")
		workerPprofURL   = flag.String("worker-pprof", "http://127.0.0.1:21607", "worker pprof base URL")
		nodesimStatus    = flag.String("nodesim-status", "", "nodesim status.json path")
		servePID         = flag.Int("serve-pid", 0, "serve process PID")
		workerPID        = flag.Int("worker-pid", 0, "worker process PID")
		psqlBin          = flag.String("psql", "psql", "psql binary path")
		pgURL            = flag.String("pg-url", "", "postgres connection URL")
		pgDBName         = flag.String("pg-db", "pandora_agy4", "postgres database name for pg_stat_activity")
		fixturePath      = flag.String("fixture", "", "fixture JSON path")
		outDir           = flag.String("out", "", "output directory for metrics.csv, summary.json, pprof/")
		duration         = flag.Duration("duration", 10*time.Minute, "soak duration")
		sampleInterval   = flag.Duration("sample-interval", time.Minute, "telemetry sample interval")
		cpuProfileSec    = flag.Int("cpu-profile-sec", 15, "pprof CPU profile duration seconds")
	)
	flag.Parse()

	if *fixturePath == "" || *outDir == "" {
		fmt.Fprintln(os.Stderr, "-fixture and -out are required")
		os.Exit(2)
	}
	if err := os.MkdirAll(filepath.Join(*outDir, "pprof"), 0o755); err != nil {
		fatalf("mkdir out: %v", err)
	}

	rawFix, err := os.ReadFile(*fixturePath)
	if err != nil {
		fatalf("read fixture: %v", err)
	}
	var fix Fixture
	if err := json.Unmarshal(rawFix, &fix); err != nil {
		fatalf("parse fixture: %v", err)
	}
	if len(fix.SeedTokens) == 0 || len(fix.Users) == 0 {
		fatalf("fixture missing seed_tokens or users")
	}

	base := strings.TrimRight(*pubURL, "/")
	sharedClient := newClient(false)

	var (
		authUsers    []UserSpec
		refreshSess  []*liveSess
		readSess     []*liveSess
		writeSess    []*liveSess
		errLog       errRing
		etagMu       sync.RWMutex
		etags        = make(map[string]string, len(fix.SeedTokens))
		primedTokens []string
	)

	// 预热登录 refresh / read / write 会话，并预取前 200 条订阅 ETag 供 304 路径使用
	for _, u := range fix.Users {
		switch u.Role {
		case "auth":
			authUsers = append(authUsers, u)
		case "refresh":
			s := &liveSess{user: u, client: newClient(true)}
			if err := doLogin(s, base); err != nil {
				fatalf("initial login refresh user %s: %v", u.Email, err)
			}
			refreshSess = append(refreshSess, s)
		case "read":
			s := &liveSess{user: u, client: newClient(true)}
			if err := doLogin(s, base); err != nil {
				fatalf("initial login read user %s: %v", u.Email, err)
			}
			readSess = append(readSess, s)
		case "write":
			s := &liveSess{user: u, client: newClient(true)}
			if err := doLogin(s, base); err != nil {
				fatalf("initial login write user %s: %v", u.Email, err)
			}
			writeSess = append(writeSess, s)
		}
	}

	primeCount := len(fix.SeedTokens)
	if primeCount > 120 {
		primeCount = 120
	}
	uas := []string{"mihomo/1.19.0", "sing-box 1.12.0", "v2rayN/7.0"}
	for i := 0; i < primeCount; i++ {
		tok := fix.SeedTokens[i]
		ua := uas[i%len(uas)]
		req, _ := http.NewRequest(http.MethodGet, base+"/"+fix.SubPrefix+"/"+tok, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := sharedClient.Do(req)
		if err != nil {
			fatalf("prime sub pull %s: %v", tok, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			fatalf("prime sub pull %s: status=%d", tok, resp.StatusCode)
		}
		if et := resp.Header.Get("ETag"); et != "" {
			etags[tok+"|"+ua] = et
			primedTokens = append(primedTokens, tok+"|"+ua)
		}
	}
	if len(primedTokens) == 0 {
		fatalf("no ETag returned during sub pull priming")
	}
	fmt.Printf("[soakload] primed %d ETag pairs, auth=%d refresh=%d read=%d write=%d, duration=%s\n",
		len(primedTokens), len(authUsers), len(refreshSess), len(readSess), len(writeSess), *duration)

	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()

	var (
		bSubFull bucket
		bSub304  bucket
		bLogin   bucket
		bRefresh bucket
		bRead    bucket
		bOrder   bucket
		wg       sync.WaitGroup
		orderSeq atomic.Int64
		sub304NM atomic.Int64
	)

	// 1) 订阅全量拉取：20 req/s（4 workers，每 200ms 1 次）
	startWorkerPool := func(n int, interval time.Duration, fn func(workerID int, iter int64)) {
		for w := 0; w < n; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				// 错峰启动避免瞬间齐射
				offset := time.Duration(wid) * (interval / time.Duration(n))
				select {
				case <-ctx.Done():
					return
				case <-time.After(offset):
				}
				tk := time.NewTicker(interval)
				defer tk.Stop()
				var iter int64
				for {
					fn(wid, iter)
					iter++
					select {
					case <-ctx.Done():
						return
					case <-tk.C:
					}
				}
			}(w)
		}
	}

	// Workload 1a: 订阅全量拉取 200（~20 req/s）
	startWorkerPool(4, 200*time.Millisecond, func(wid int, iter int64) {
		idx := int((iter*4 + int64(wid)) % int64(len(fix.SeedTokens)))
		tok := fix.SeedTokens[idx]
		ua := uas[int(iter+int64(wid))%len(uas)]
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+fix.SubPrefix+"/"+tok, nil)
		req.Header.Set("User-Agent", ua)
		t0 := time.Now()
		resp, err := sharedClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			bSubFull.add(time.Since(t0), false)
			errLog.add("sub_full err: " + err.Error())
			return
		}
		n, _ := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		ok := resp.StatusCode == http.StatusOK && n > 0
		if ok {
			if et := resp.Header.Get("ETag"); et != "" {
				etagMu.Lock()
				etags[tok+"|"+ua] = et
				etagMu.Unlock()
			}
		} else {
			errLog.add(fmt.Sprintf("sub_full status=%d bytes=%d", resp.StatusCode, n))
		}
		bSubFull.add(time.Since(t0), ok)
	})

	// Workload 1b: 订阅 304 校验拉取（~25 req/s）
	startWorkerPool(5, 200*time.Millisecond, func(wid int, iter int64) {
		key := primedTokens[int((iter*5+int64(wid))%int64(len(primedTokens)))]
		parts := strings.SplitN(key, "|", 2)
		tok, ua := parts[0], parts[1]
		etagMu.RLock()
		et := etags[key]
		etagMu.RUnlock()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+fix.SubPrefix+"/"+tok, nil)
		req.Header.Set("User-Agent", ua)
		req.Header.Set("If-None-Match", et)
		t0 := time.Now()
		resp, err := sharedClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			bSub304.add(time.Since(t0), false)
			errLog.add("sub_304 err: " + err.Error())
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		ok := resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusOK
		if resp.StatusCode == http.StatusNotModified {
			sub304NM.Add(1)
		} else if resp.StatusCode == http.StatusOK {
			if newET := resp.Header.Get("ETag"); newET != "" {
				etagMu.Lock()
				etags[key] = newET
				etagMu.Unlock()
			}
		}
		if !ok {
			errLog.add(fmt.Sprintf("sub_304 status=%d", resp.StatusCode))
		}
		bSub304.add(time.Since(t0), ok)
	})

	// Workload 3a: 用户登录（~1.2 req/s，覆盖真实 Argon2id 校验与会话签发）
	if len(authUsers) > 0 {
		startWorkerPool(2, 1650*time.Millisecond, func(wid int, iter int64) {
			u := authUsers[int((iter*2+int64(wid))%int64(len(authUsers)))]
			body := fmt.Sprintf(`{"email":%q,"password":%q}`, u.Email, u.Password)
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/auth/login", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			t0 := time.Now()
			resp, err := sharedClient.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				bLogin.add(time.Since(t0), false)
				errLog.add("login err: " + err.Error())
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			ok := resp.StatusCode == http.StatusOK
			if !ok {
				errLog.add(fmt.Sprintf("login status=%d body=%s", resp.StatusCode, trunc(string(b), 120)))
			}
			bLogin.add(time.Since(t0), ok)
		})
	}

	// Workload 3b: 用户 refresh 轮换（~4 req/s，单会话加锁确保合法 cookie 轮换不误踩重放吊销）
	if len(refreshSess) > 0 {
		startWorkerPool(2, 500*time.Millisecond, func(wid int, iter int64) {
			s := refreshSess[int((iter*2+int64(wid))%int64(len(refreshSess)))]
			s.mu.Lock()
			defer s.mu.Unlock()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/auth/refresh", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			t0 := time.Now()
			resp, err := s.client.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				bRefresh.add(time.Since(t0), false)
				errLog.add("refresh err: " + err.Error())
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			ok := resp.StatusCode == http.StatusOK
			if ok {
				var out struct {
					AccessToken string `json:"access_token"`
				}
				if json.Unmarshal(b, &out) == nil && out.AccessToken != "" {
					s.token = out.AccessToken
				}
			} else {
				errLog.add(fmt.Sprintf("refresh status=%d body=%s", resp.StatusCode, trunc(string(b), 120)))
				_ = doLogin(s, base)
			}
			bRefresh.add(time.Since(t0), ok)
		})
	}

	// Workload 3c: 已登录用户端读接口（~15 req/s）
	if len(readSess) > 0 {
		readPaths := []string{"/v1/me/subscriptions", "/v1/plans", "/v1/orders?limit=20"}
		startWorkerPool(3, 200*time.Millisecond, func(wid int, iter int64) {
			s := readSess[int((iter*3+int64(wid))%int64(len(readSess)))]
			path := readPaths[int(iter+int64(wid))%len(readPaths)]
			s.mu.Lock()
			tok := s.token
			s.mu.Unlock()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			t0 := time.Now()
			resp, err := sharedClient.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				bRead.add(time.Since(t0), false)
				errLog.add("read err: " + err.Error())
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized {
				s.mu.Lock()
				_ = doLogin(s, base)
				tok = s.token
				s.mu.Unlock()
				req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
				req2.Header.Set("Authorization", "Bearer "+tok)
				resp, err = sharedClient.Do(req2)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					bRead.add(time.Since(t0), false)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			ok := resp.StatusCode == http.StatusOK
			if !ok {
				errLog.add(fmt.Sprintf("read %s status=%d", path, resp.StatusCode))
			}
			bRead.add(time.Since(t0), ok)
		})
	}

	// Workload 4: 下单（续费）+ 创建支付意图 + 签名易支付成功回调（~1.5 完整单/秒）
	if len(writeSess) > 0 && fix.EpayCode != "" {
		startWorkerPool(2, 1300*time.Millisecond, func(wid int, iter int64) {
			s := writeSess[int((iter*2+int64(wid))%int64(len(writeSess)))]
			s.mu.Lock()
			defer s.mu.Unlock()
			seq := orderSeq.Add(1)
			t0 := time.Now()
			ok, detail := runRenewAndEpay(ctx, base, s, fix.EpayCode, fix.EpayKey, seq)
			if ctx.Err() != nil && !ok {
				return
			}
			if !ok {
				errLog.add("order_pay: " + detail)
			}
			bOrder.add(time.Since(t0), ok)
		})
	}

	// pprof 定时抓取协程：开头（10% 处）、中间（50% 处）、结尾（85% 处）
	var pprofWG sync.WaitGroup
	schedulePprof := func(stage string, delay time.Duration) {
		pprofWG.Add(1)
		go func() {
			defer pprofWG.Done()
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			stageDir := filepath.Join(*outDir, "pprof", stage)
			_ = os.MkdirAll(stageDir, 0o755)
			fmt.Printf("[soakload] capturing pprof stage=%s...\n", stage)
			capturePprof(stageDir, "serve", *servePprofURL, *cpuProfileSec)
			capturePprof(stageDir, "worker", *workerPprofURL, *cpuProfileSec)
		}()
	}
	schedulePprof("start", *duration/10)
	schedulePprof("mid", *duration/2)
	schedulePprof("end", (*duration*85)/100)

	// 按分钟采样
	csvFile, err := os.Create(filepath.Join(*outDir, "metrics.csv"))
	if err != nil {
		fatalf("create metrics.csv: %v", err)
	}
	cw := csv.NewWriter(csvFile)
	_ = cw.Write([]string{
		"minute", "total_reqs", "total_errs", "err_pct", "p50_ms", "p95_ms", "p99_ms",
		"sub200_reqs", "sub200_p95_ms", "sub304_reqs", "sub304_p95_ms",
		"login_reqs", "login_p95_ms", "refresh_reqs", "refresh_p95_ms",
		"read_reqs", "read_p95_ms", "order_reqs", "order_p95_ms",
		"serve_rss_mb", "worker_rss_mb", "serve_goroutines", "worker_goroutines",
		"pg_active", "pg_idle", "pg_total", "nodesim_connected", "nodesim_reports",
	})
	cw.Flush()

	var (
		allSamples   []float64
		allReqs      int64
		allErrs      int64
		stAll        []float64
		stAllR, stE  int64
		stSubF       []float64
		stSubFR, sfe int64
		stSub3       []float64
		stSub3R, s3e int64
		stLog        []float64
		stLogR, sle  int64
		stRef        []float64
		stRefR, sre  int64
		stRd         []float64
		stRdR, srde  int64
		stOrd        []float64
		stOrdR, soe  int64
		minutes      []MinuteRecord
	)

	sampler := time.NewTicker(*sampleInterval)
	defer sampler.Stop()

	minIdx := 0
	collectMinute := func() {
		minIdx++
		sF, rF, eF := bSubFull.drain()
		s3, r3, e3 := bSub304.drain()
		sL, rL, eL := bLogin.drain()
		sRf, rRf, eRf := bRefresh.drain()
		sRd, rRd, eRd := bRead.drain()
		sO, rO, eO := bOrder.drain()

		comb := make([]float64, 0, len(sF)+len(s3)+len(sL)+len(sRf)+len(sRd)+len(sO))
		comb = append(comb, sF...)
		comb = append(comb, s3...)
		comb = append(comb, sL...)
		comb = append(comb, sRf...)
		comb = append(comb, sRd...)
		comb = append(comb, sO...)
		totR := rF + r3 + rL + rRf + rRd + rO
		totE := eF + e3 + eL + eRf + eRd + eO

		allSamples = append(allSamples, comb...)
		allReqs += totR
		allErrs += totE
		if minIdx > 1 || *duration < 2**sampleInterval {
			stAll = append(stAll, comb...)
			stAllR += totR
			stE += totE
			stSubF = append(stSubF, sF...)
			stSubFR += rF
			sfe += eF
			stSub3 = append(stSub3, s3...)
			stSub3R += r3
			s3e += e3
			stLog = append(stLog, sL...)
			stLogR += rL
			sle += eL
			stRef = append(stRef, sRf...)
			stRefR += rRf
			sre += eRf
			stRd = append(stRd, sRd...)
			stRdR += rRd
			srde += eRd
			stOrd = append(stOrd, sO...)
			stOrdR += rO
			soe += eO
		}

		rec := MinuteRecord{
			Minute:           minIdx,
			Total:            summarize(comb, totR, totE),
			SubFull:          summarize(sF, rF, eF),
			Sub304:           summarize(s3, r3, e3),
			Login:            summarize(sL, rL, eL),
			Refresh:          summarize(sRf, rRf, eRf),
			Read:             summarize(sRd, rRd, eRd),
			OrderPay:         summarize(sO, rO, eO),
			ServeRSSMB:       readRSSMB(*servePID),
			WorkerRSSMB:      readRSSMB(*workerPID),
			ServeGoroutines:  scrapeGoroutines(*serveMetricsURL),
			WorkerGoroutines: scrapeGoroutines(*workerMetricsURL),
		}
		rec.PGActive, rec.PGIdle, rec.PGTotal = queryPGConns(*psqlBin, *pgURL, *pgDBName)
		rec.NodesimConnected, rec.NodesimReports = readNodesimStatus(*nodesimStatus)
		minutes = append(minutes, rec)

		errPct := 0.0
		if totR > 0 {
			errPct = math.Round(float64(totE)*10000/float64(totR)) / 100
		}
		_ = cw.Write([]string{
			strconv.Itoa(rec.Minute),
			strconv.FormatInt(rec.Total.Reqs, 10),
			strconv.FormatInt(rec.Total.Errs, 10),
			fmt.Sprintf("%.2f", errPct),
			fmt.Sprintf("%.2f", rec.Total.P50),
			fmt.Sprintf("%.2f", rec.Total.P95),
			fmt.Sprintf("%.2f", rec.Total.P99),
			strconv.FormatInt(rec.SubFull.Reqs, 10),
			fmt.Sprintf("%.2f", rec.SubFull.P95),
			strconv.FormatInt(rec.Sub304.Reqs, 10),
			fmt.Sprintf("%.2f", rec.Sub304.P95),
			strconv.FormatInt(rec.Login.Reqs, 10),
			fmt.Sprintf("%.2f", rec.Login.P95),
			strconv.FormatInt(rec.Refresh.Reqs, 10),
			fmt.Sprintf("%.2f", rec.Refresh.P95),
			strconv.FormatInt(rec.Read.Reqs, 10),
			fmt.Sprintf("%.2f", rec.Read.P95),
			strconv.FormatInt(rec.OrderPay.Reqs, 10),
			fmt.Sprintf("%.2f", rec.OrderPay.P95),
			fmt.Sprintf("%.2f", rec.ServeRSSMB),
			fmt.Sprintf("%.2f", rec.WorkerRSSMB),
			strconv.Itoa(rec.ServeGoroutines),
			strconv.Itoa(rec.WorkerGoroutines),
			strconv.Itoa(rec.PGActive),
			strconv.Itoa(rec.PGIdle),
			strconv.Itoa(rec.PGTotal),
			strconv.Itoa(rec.NodesimConnected),
			strconv.FormatInt(rec.NodesimReports, 10),
		})
		cw.Flush()
		fmt.Printf("[min %02d] reqs=%d errs=%d(%.2f%%) p50=%.1fms p95=%.1fms p99=%.1fms | sub200=%.1fms sub304=%.1fms order=%.1fms | rss=%.1f/%.1fMB go=%d/%d pg=%d/%d sim=%d/%d\n",
			rec.Minute, rec.Total.Reqs, rec.Total.Errs, errPct,
			rec.Total.P50, rec.Total.P95, rec.Total.P99,
			rec.SubFull.P95, rec.Sub304.P95, rec.OrderPay.P95,
			rec.ServeRSSMB, rec.WorkerRSSMB, rec.ServeGoroutines, rec.WorkerGoroutines,
			rec.PGActive, rec.PGTotal, rec.NodesimConnected, rec.NodesimReports)
	}

	done := false
	for !done {
		select {
		case <-sampler.C:
			collectMinute()
		case <-ctx.Done():
			done = true
		}
	}
	wg.Wait()
	pprofWG.Wait()
	// 收尾采集剩余窗口（若不足一分钟且有样本）
	if bSubFull.reqs+bSub304.reqs+bLogin.reqs+bRefresh.reqs+bRead.reqs+bOrder.reqs > 0 {
		collectMinute()
	}
	_ = csvFile.Close()

	sum := Summary{
		DurationSec:    int(duration.Seconds()),
		All:            summarize(allSamples, allReqs, allErrs),
		Steady:         summarize(stAll, stAllR, stE),
		SubFullSteady:  summarize(stSubF, stSubFR, sfe),
		Sub304Steady:   summarize(stSub3, stSub3R, s3e),
		LoginSteady:    summarize(stLog, stLogR, sle),
		RefreshSteady:  summarize(stRef, stRefR, sre),
		ReadSteady:     summarize(stRd, stRdR, srde),
		OrderPaySteady: summarize(stOrd, stOrdR, soe),
		Sub304NotMod:   sub304NM.Load(),
		SampleErrors:   errLog.msgs,
		Minutes:        minutes,
	}
	if allReqs > 0 {
		sum.ErrRatePct = math.Round(float64(allErrs)*10000/float64(allReqs)) / 100
	}
	if len(minutes) > 0 {
		sum.ServeRSSStartMB = minutes[0].ServeRSSMB
		sum.ServeRSSEndMB = minutes[len(minutes)-1].ServeRSSMB
		sum.WorkerRSSStartMB = minutes[0].WorkerRSSMB
		sum.WorkerRSSEndMB = minutes[len(minutes)-1].WorkerRSSMB
		sum.ServeGoStart = minutes[0].ServeGoroutines
		sum.ServeGoEnd = minutes[len(minutes)-1].ServeGoroutines
		sum.WorkerGoStart = minutes[0].WorkerGoroutines
		sum.WorkerGoEnd = minutes[len(minutes)-1].WorkerGoroutines
		sum.NodesimReports = minutes[len(minutes)-1].NodesimReports
		for _, m := range minutes {
			if m.ServeRSSMB > sum.ServeRSSMaxMB {
				sum.ServeRSSMaxMB = m.ServeRSSMB
			}
			if m.ServeGoroutines > sum.ServeGoMax {
				sum.ServeGoMax = m.ServeGoroutines
			}
			if m.PGTotal > sum.PGMaxTotal {
				sum.PGMaxTotal = m.PGTotal
			}
			if m.PGActive > sum.PGMaxActive {
				sum.PGMaxActive = m.PGActive
			}
		}
	}
	rawSum, _ := json.MarshalIndent(sum, "", "  ")
	_ = os.WriteFile(filepath.Join(*outDir, "summary.json"), rawSum, 0o644)
	fmt.Printf("[soakload] DONE total=%d errs=%d(%.2f%%) steady_p50=%.2fms steady_p95=%.2fms steady_p99=%.2fms serve_rss=%.1f->%.1fMB serve_go=%d->%d pg_max=%d\n",
		sum.All.Reqs, sum.All.Errs, sum.ErrRatePct, sum.Steady.P50, sum.Steady.P95, sum.Steady.P99,
		sum.ServeRSSStartMB, sum.ServeRSSEndMB, sum.ServeGoStart, sum.ServeGoEnd, sum.PGMaxTotal)
}
