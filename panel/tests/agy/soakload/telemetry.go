package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type bucket struct {
	mu      sync.Mutex
	samples []float64 // ms
	reqs    int64
	errs    int64
}

func (b *bucket) add(dur time.Duration, ok bool) {
	ms := float64(dur.Microseconds()) / 1000.0
	b.mu.Lock()
	b.reqs++
	if !ok {
		b.errs++
	}
	b.samples = append(b.samples, ms)
	b.mu.Unlock()
}

type bucketSnap struct {
	Reqs int64   `json:"reqs"`
	Errs int64   `json:"errs"`
	P50  float64 `json:"p50_ms"`
	P95  float64 `json:"p95_ms"`
	P99  float64 `json:"p99_ms"`
}

func (b *bucket) drain() ([]float64, int64, int64) {
	b.mu.Lock()
	s := b.samples
	r := b.reqs
	e := b.errs
	b.samples = make([]float64, 0, len(s))
	b.reqs = 0
	b.errs = 0
	b.mu.Unlock()
	return s, r, e
}

func summarize(samples []float64, reqs, errs int64) bucketSnap {
	if len(samples) == 0 {
		return bucketSnap{Reqs: reqs, Errs: errs}
	}
	cp := make([]float64, len(samples))
	copy(cp, samples)
	sort.Float64s(cp)
	pct := func(p float64) float64 {
		idx := int(math.Ceil(p*float64(len(cp)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return math.Round(cp[idx]*100) / 100
	}
	return bucketSnap{
		Reqs: reqs,
		Errs: errs,
		P50:  pct(0.50),
		P95:  pct(0.95),
		P99:  pct(0.99),
	}
}

type MinuteRecord struct {
	Minute           int        `json:"minute"`
	Total            bucketSnap `json:"total"`
	SubFull          bucketSnap `json:"sub_full"`
	Sub304           bucketSnap `json:"sub_304"`
	Login            bucketSnap `json:"login"`
	Refresh          bucketSnap `json:"refresh"`
	Read             bucketSnap `json:"read"`
	OrderPay         bucketSnap `json:"order_pay"`
	ServeRSSMB       float64    `json:"serve_rss_mb"`
	WorkerRSSMB      float64    `json:"worker_rss_mb"`
	ServeGoroutines  int        `json:"serve_goroutines"`
	WorkerGoroutines int        `json:"worker_goroutines"`
	PGActive         int        `json:"pg_active"`
	PGIdle           int        `json:"pg_idle"`
	PGTotal          int        `json:"pg_total"`
	NodesimConnected int        `json:"nodesim_connected"`
	NodesimReports   int64      `json:"nodesim_reports"`
}

type Summary struct {
	DurationSec      int            `json:"duration_sec"`
	All              bucketSnap     `json:"all"`
	Steady           bucketSnap     `json:"steady_excl_m1"`
	SubFullSteady    bucketSnap     `json:"sub_full_steady"`
	Sub304Steady     bucketSnap     `json:"sub_304_steady"`
	LoginSteady      bucketSnap     `json:"login_steady"`
	RefreshSteady    bucketSnap     `json:"refresh_steady"`
	ReadSteady       bucketSnap     `json:"read_steady"`
	OrderPaySteady   bucketSnap     `json:"order_pay_steady"`
	ErrRatePct       float64        `json:"err_rate_pct"`
	ServeRSSStartMB  float64        `json:"serve_rss_start_mb"`
	ServeRSSEndMB    float64        `json:"serve_rss_end_mb"`
	ServeRSSMaxMB    float64        `json:"serve_rss_max_mb"`
	WorkerRSSStartMB float64        `json:"worker_rss_start_mb"`
	WorkerRSSEndMB   float64        `json:"worker_rss_end_mb"`
	ServeGoStart     int            `json:"serve_goroutines_start"`
	ServeGoEnd       int            `json:"serve_goroutines_end"`
	ServeGoMax       int            `json:"serve_goroutines_max"`
	WorkerGoStart    int            `json:"worker_goroutines_start"`
	WorkerGoEnd      int            `json:"worker_goroutines_end"`
	PGMaxTotal       int            `json:"pg_max_total"`
	PGMaxActive      int            `json:"pg_max_active"`
	NodesimReports   int64          `json:"nodesim_reports_end"`
	Sub304NotMod     int64          `json:"sub_304_not_modified_count"`
	SampleErrors     []string       `json:"sample_errors"`
	Minutes          []MinuteRecord `json:"minutes"`
}

type errRing struct {
	mu   sync.Mutex
	msgs []string
}

func (r *errRing) add(msg string) {
	r.mu.Lock()
	if len(r.msgs) < 40 {
		r.msgs = append(r.msgs, msg)
	}
	r.mu.Unlock()
}

func readRSSMB(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return math.Round((kb/1024.0)*100) / 100
}

func scrapeGoroutines(metricsURL string) int {
	if metricsURL == "" {
		return 0
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(metricsURL)
	if err != nil {
		return 0
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "go_goroutines ") {
			f, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "go_goroutines ")), 64)
			if err == nil {
				return int(f)
			}
		}
	}
	return 0
}

func queryPGConns(psqlBin, pgURL, dbName string) (active, idle, total int) {
	if pgURL == "" {
		return 0, 0, 0
	}
	q := fmt.Sprintf("SELECT coalesce(count(*) FILTER (WHERE state='active'),0), coalesce(count(*) FILTER (WHERE state='idle'),0), count(*) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid();", dbName)
	out, err := exec.Command(psqlBin, pgURL, "-X", "-qAtF", ",", "-c", q).Output()
	if err != nil {
		return 0, 0, 0
	}
	parts := strings.Split(strings.TrimSpace(string(out)), ",")
	if len(parts) != 3 {
		return 0, 0, 0
	}
	active, _ = strconv.Atoi(parts[0])
	idle, _ = strconv.Atoi(parts[1])
	total, _ = strconv.Atoi(parts[2])
	return
}

func readNodesimStatus(path string) (connected int, reports int64) {
	if path == "" {
		return 0, 0
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	var st struct {
		Servers map[string]struct {
			Connected           bool  `json:"connected"`
			TrafficReportsAcked int64 `json:"traffic_reports_acked"`
			TrafficReportsSent  int64 `json:"traffic_reports_sent"`
		} `json:"servers"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return 0, 0
	}
	for _, srv := range st.Servers {
		if srv.Connected {
			connected++
		}
		if srv.TrafficReportsAcked > 0 {
			reports += srv.TrafficReportsAcked
		} else {
			reports += srv.TrafficReportsSent
		}
	}
	return connected, reports
}

func capturePprof(dir, name, baseURL string, cpuSec int) {
	if baseURL == "" {
		return
	}
	fetch := func(path, file string, timeout time.Duration) {
		c := &http.Client{Timeout: timeout}
		resp, err := c.Get(strings.TrimRight(baseURL, "/") + path)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}
		b, err := io.ReadAll(resp.Body)
		if err == nil {
			_ = os.WriteFile(filepath.Join(dir, file), b, 0o644)
		}
	}
	fetch("/debug/pprof/heap", name+"-heap.pb.gz", 15*time.Second)
	fetch("/debug/pprof/goroutine?debug=1", name+"-goroutine.txt", 15*time.Second)
	if cpuSec > 0 {
		fetch(fmt.Sprintf("/debug/pprof/profile?seconds=%d", cpuSec), name+"-cpu.pb.gz", time.Duration(cpuSec+20)*time.Second)
	}
}
