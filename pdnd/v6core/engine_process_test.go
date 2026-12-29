package v6core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// TestV6HelperProcess is launched through a tiny shell wrapper. The wrapper
// extracts the users file and listen address, then invokes this test directly.
func TestV6HelperProcess(t *testing.T) {
	if os.Getenv("V6_HELPER") != "1" {
		return
	}
	ln, err := net.Listen("tcp", os.Getenv("V6_HELPER_LISTEN"))
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "helper listen failed: %v\n", err)
		return
	}
	defer ln.Close()
	if parent := os.NewFile(uintptr(3), "parent-death"); parent != nil {
		go func() {
			buf := make([]byte, 1)
			_, _ = parent.Read(buf)
			_ = ln.Close()
			os.Exit(0)
		}()
	}
	var mu sync.Mutex
	trafficSeq, onlineSeq := uint64(0), uint64(0)
	users := func() []uint64 {
		f, err := os.Open(os.Getenv("V6_HELPER_USERS"))
		if err != nil {
			return []uint64{1}
		}
		defer f.Close()
		seen := map[uint64]bool{}
		var ids []uint64
		s := bufio.NewScanner(f)
		for s.Scan() {
			fields := strings.Split(s.Text(), "\t")
			if len(fields) < 2 || fields[0] != "user" {
				continue
			}
			id, e := strconv.ParseUint(fields[1], 10, 64)
			if e == nil && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return []uint64{1}
		}
		return ids
	}
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGWINCH, syscall.SIGURG, syscall.SIGTERM)
	defer signal.Stop(signals)
	for sig := range signals {
		mu.Lock()
		switch sig {
		case syscall.SIGHUP:
			_, _ = fmt.Fprintln(os.Stderr, "users_reload ok=1")
		case syscall.SIGWINCH:
			trafficSeq++
			ids := users()
			_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap_begin seq=%d count=%d dropped=0\n", trafficSeq, len(ids))
			for _, id := range ids {
				up := trafficSeq * 100
				_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap user_id=%d gen=1 up=%d down=%d final=0\n", id, up, up*2)
			}
			_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap_end seq=%d\n", trafficSeq)
		case syscall.SIGURG:
			onlineSeq++
			_, _ = fmt.Fprintf(os.Stderr, "user_online_begin seq=%d users=1 devices=2\n", onlineSeq)
			_, _ = fmt.Fprintln(os.Stderr, "user_online user_id=1 device=203.0.113.1 conns=1 source=main")
			_, _ = fmt.Fprintln(os.Stderr, "user_online user_id=1 device=2001:db8::/64 conns=1 source=main")
			_, _ = fmt.Fprintf(os.Stderr, "user_online_end seq=%d\n", onlineSeq)
		case syscall.SIGTERM:
			if os.Getenv("V6_HELPER_FINAL_ON_TERM") == "1" {
				trafficSeq++
				ids := users()
				_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap_begin seq=%d count=%d dropped=0\n", trafficSeq, len(ids))
				for _, id := range ids {
					up := trafficSeq*100 + 77
					down := trafficSeq*200 + 88
					_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap user_id=%d gen=1 up=%d down=%d final=1\n", id, up, down)
				}
				_, _ = fmt.Fprintf(os.Stderr, "user_traffic_snap_end seq=%d\n", trafficSeq)
			}
			return
		}
		mu.Unlock()
	}
}

func helperScript(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "v6-helper.sh")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	body := "#!/bin/sh\n" +
		"users=\"\"\nlisten=\"\"\n" +
		"while [ \"$#\" -gt 0 ]; do\n" +
		"  case \"$1\" in\n" +
		"    --users-file) users=\"$2\"; shift 2 ;;\n" +
		"    --listen) listen=\"$2\"; shift 2 ;;\n" +
		"    *) shift ;;\n" +
		"  esac\ndone\n" +
		"export V6_HELPER=1 V6_HELPER_USERS=\"$users\" V6_HELPER_LISTEN=\"$listen\"\n" +
		"exec " + quote(os.Args[0]) + " -test.run=^TestV6HelperProcess$\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return script
}

func testPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func testConfig(port int) *core.InboundConfig {
	return &core.InboundConfig{Tag: "test", Protocol: "mieru", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"transport": "tcp"}}
}

func newTestEngine(t *testing.T) (*Engine, *inboundState) {
	t.Helper()
	e := NewEngine(Options{BinPath: helperScript(t), StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true, TrafficFlushIntervalSec: 1})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	users := []core.User{{ID: 1, UUID: "user-one"}, {ID: 2, UUID: "user-two"}}
	if err := e.ApplyInboundWithUsers(testConfig(testPort(t)), nil, users); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	s := e.inbounds["test"]
	e.mu.Unlock()
	if s == nil || s.process == nil {
		t.Fatal("child did not start")
	}
	t.Cleanup(func() { _, _ = e.CloseAndDrainTraffic() })
	return e, s
}

func TestEngineProcessUserLifecycle(t *testing.T) {
	e, s := newTestEngine(t)
	if err := e.DelUsers("test", []string{"user-one"}); err != nil {
		t.Fatal(err)
	}
	err := e.AddUsers("test", []core.User{
		{ID: 3, UUID: "user-three"},
		{ID: 4, UUID: "limited", SpeedLimit: 10, ConnLimit: 5},
		{ID: 5, UUID: "bad-limit", SpeedLimit: -1},
	})
	var rejected *UserLimitsRejectedError
	if !errors.As(err, &rejected) || !strings.Contains(rejected.Error(), "uid=5") {
		t.Fatalf("expected invalid limit user rejection, got %v", err)
	}
	raw, readErr := os.ReadFile(filepath.Join(s.dir, "users.tab"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(raw)
	if strings.Contains(text, "user-one") || strings.Contains(text, "bad-limit") || !strings.Contains(text, "user-three") || !strings.Contains(text, "limited") {
		t.Fatalf("unexpected users file %q", text)
	}
	if !strings.Contains(text, "limit\t4\tspeed_kbps\t10\n") || !strings.Contains(text, "limit\t4\tconns\t5\n") {
		t.Fatalf("expected speed/conn limit lines in users file %q", text)
	}
	err = e.UpsertUsers("test", []core.User{{ID: 3, UUID: "user-three", SpeedLimit: -1}, {ID: 2, UUID: "user-two", ConnLimit: 3}})
	if err == nil || !strings.Contains(err.Error(), "uid=3") {
		t.Fatalf("expected upsert rejection for negative limit, got %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(s.dir, "users.tab"))
	text = string(raw)
	if strings.Contains(text, "user-three") || !strings.Contains(text, "user-two") || !strings.Contains(text, "limit\t2\tconns\t3\n") {
		t.Fatalf("upsert did not kick invalid user or render conn limit: %q", text)
	}
}

func TestEngineProcessTrafficAndOnline(t *testing.T) {
	e, _ := newTestEngine(t)
	online := e.OnlineIPs("test")
	if len(online[1]) != 2 || online[1][0] != "2001:db8::/64" || online[1][1] != "203.0.113.1" {
		t.Fatalf("online=%v", online)
	}
	traffic, err := e.GetTraffic("test")
	if err != nil || len(traffic) != 2 || traffic[0].Upload <= 0 {
		t.Fatalf("traffic=%v err=%v", traffic, err)
	}
}

func TestEngineRestartKeepsSupervision(t *testing.T) {
	e, s := newTestEngine(t)
	oldPID := s.process.cmd.Process.Pid
	if err := s.process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var first *childProcess
	if !waitFor(t, 5*time.Second, func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		first = e.inbounds["test"].process
		return first != nil && first.cmd.Process.Pid != oldPID
	}) {
		t.Fatal("first restart did not happen")
	}
	pid := first.cmd.Process.Pid
	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, 5*time.Second, func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		p := e.inbounds["test"].process
		return p != nil && p.cmd.Process.Pid != pid
	}) {
		t.Fatal("second restart did not happen")
	}
}

func TestEngineApplyFailureTruthfulAndSecretPermissions(t *testing.T) {
	e, s := newTestEngine(t)
	pid := s.process.cmd.Process.Pid
	bad := testConfig(testPort(t))
	bad.Raw = map[string]any{"unsupported_field": true}
	err := e.ApplyInbound(bad, nil)
	var applyErr *core.ConfigApplyError
	if !errors.As(err, &applyErr) || !applyErr.PreviousPreserved {
		t.Fatalf("expected preserved preflight error, got %v", err)
	}
	e.mu.Lock()
	if e.inbounds["test"].process.cmd.Process.Pid != pid {
		t.Fatal("old process changed after preflight failure")
	}
	e.mu.Unlock()
	e.opts.BinPath = filepath.Join(t.TempDir(), "missing-child")
	err = e.ApplyInbound(testConfig(testPort(t)), nil)
	if errors.As(err, &applyErr) && applyErr.PreviousPreserved {
		t.Fatalf("stage 2 failure lied about preservation: %v", err)
	}
	if err == nil {
		t.Fatal("expected stage 2 start failure")
	}
	if _, ok := e.inbounds["test"]; ok {
		t.Fatal("failed replacement left active inbound")
	}
	rootInfo, _ := os.Stat(e.root)
	if rootInfo == nil || rootInfo.Mode().Perm() != 0700 {
		t.Fatalf("root mode=%v", rootInfo)
	}
}

func TestEngineUnrelatedLockedThreads(t *testing.T) {
	_, s := newTestEngine(t)
	if runtime.GOOS == "windows" {
		t.Skip("Unix thread pinning test")
	}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer wg.Done()
			time.Sleep(100 * time.Millisecond)
		}()
	}
	wg.Wait()
	if err := s.process.cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal(err)
	}
}

func TestParentDeathPipeStopsChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix parent-death pipe test")
	}
	e, s := newTestEngine(t)
	e.mu.Lock()
	p := s.process
	e.mu.Unlock()
	if p.parentW == nil {
		t.Fatal("parent-death pipe was not enabled")
	}
	_ = p.parentW.Close()
	if !waitFor(t, 5*time.Second, func() bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("child survived parent pipe close")
	}
}

func TestEngineConcurrentUserReloads(t *testing.T) {
	e, _ := newTestEngine(t)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			user := core.User{ID: int64(100 + i), UUID: fmt.Sprintf("concurrent-%d", i)}
			switch i % 3 {
			case 0:
				_ = e.AddUsers("test", []core.User{user})
			case 1:
				_ = e.UpsertUsers("test", []core.User{user})
			default:
				_ = e.DelUsers("test", []string{user.UUID})
			}
		}(i)
	}
	wg.Wait()
}

func TestReloadUsersChildExitReturnsWithoutRecreatingDeletedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix signal helper")
	}
	dir := filepath.Join(t.TempDir(), "inbound")
	cmd := exec.Command("sh", "-c", "trap '' HUP; sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	state := &inboundState{tag: "reload", dir: dir, spec: &TranslatedInbound{UsersProto: UsersProtoMieru}, users: map[string]core.User{"old": {ID: 1, UUID: "old"}}, byID: map[int64]core.User{1: {ID: 1, UUID: "old"}}, usersRaw: []byte("old"), process: &childProcess{cmd: cmd, done: done}, reloadNotify: make(chan reloadResult, 1)}
	e := &Engine{inbounds: map[string]*inboundState{"reload": state}}
	go func() {
		_ = cmd.Wait()
		_ = os.RemoveAll(dir)
		close(done)
	}()
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = cmd.Process.Kill()
	}()
	start := time.Now()
	err := e.reloadUsers(state, map[string]core.User{"new": {ID: 2, UUID: "new"}}, map[int64]core.User{2: {ID: 2, UUID: "new"}}, []core.User{{ID: 2, UUID: "new"}})
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(start))
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("reload recreated deleted dir: %v", statErr)
	}
}

func TestEngineLineLimit(t *testing.T) {
	patterns := []string{filepath.Join(".", "v6_mode*.go"), filepath.Join(".", "v6core", "*.go"), filepath.Join("..", "v6_mode*.go"), filepath.Join("..", "v6core", "*.go")}
	seen := make(map[string]bool)
	var files []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range matches {
			clean := filepath.Clean(name)
			if !seen[clean] {
				seen[clean] = true
				files = append(files, clean)
			}
		}
	}
	if len(files) < 10 {
		t.Fatalf("scanned %d Go files, want at least 10", len(files))
	}
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		lines := 0
		for sc.Scan() {
			lines++
		}
		if err := sc.Err(); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		if lines > 780 {
			t.Fatalf("%s has %d lines", name, lines)
		}
	}
}

func TestEngineStartImmediateConcurrentCloseRace(t *testing.T) {
	script := helperScript(t)
	prevInterval := certificateMonitorInterval
	certificateMonitorInterval = time.Millisecond
	defer func() { certificateMonitorInterval = prevInterval }()
	for i := 0; i < 20; i++ {
		e := NewEngine(Options{BinPath: script, ProbeABI: false, ProbeABISet: true, StateDir: t.TempDir()})
		if err := e.Start(context.Background()); err != nil {
			t.Fatalf("iteration %d start failed: %v", i, err)
		}
		var wg sync.WaitGroup
		errCh := make(chan error, 4)
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				if g%2 == 0 {
					if err := e.Close(); err != nil {
						errCh <- err
					}
					return
				}
				if _, err := e.CloseAndDrainTraffic(); err != nil {
					errCh <- err
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("iteration %d close failed: %v", i, err)
		}
	}
}

func TestEngineConcurrentGetTrafficAndOnlineIPs(t *testing.T) {
	e, _ := newTestEngine(t)
	done := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 200)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if _, err := e.GetTraffic("test"); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = e.OnlineIPs("test")
			}
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent GetTraffic/OnlineIPs timed out after 5s")
	}
	close(errCh)
	for err := range errCh {
		t.Fatalf("GetTraffic failed: %v", err)
	}
}

func TestEngineDelInboundAndCloseDrainFinalTraffic(t *testing.T) {
	t.Setenv("V6_HELPER_FINAL_ON_TERM", "1")
	e := NewEngine(Options{BinPath: helperScript(t), StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true, TrafficFlushIntervalSec: 1})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.CloseAndDrainTraffic() })
	delCfg := &core.InboundConfig{Tag: "tag-del", Protocol: "mieru", Listen: "127.0.0.1", Port: testPort(t), Raw: map[string]any{"transport": "tcp"}}
	closeCfg := &core.InboundConfig{Tag: "tag-close", Protocol: "mieru", Listen: "127.0.0.1", Port: testPort(t), Raw: map[string]any{"transport": "tcp"}}
	if err := e.ApplyInboundWithUsers(delCfg, nil, []core.User{{ID: 1, UUID: "user-del"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyInboundWithUsers(closeCfg, nil, []core.User{{ID: 2, UUID: "user-close"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.DelInbound("tag-del"); err != nil {
		t.Fatal(err)
	}
	delTraffic, err := e.GetTraffic("tag-del")
	if err != nil {
		t.Fatalf("GetTraffic(tag-del) failed: %v", err)
	}
	if len(delTraffic) != 1 || delTraffic[0].ID != 1 || delTraffic[0].Upload != 177 || delTraffic[0].Download != 288 {
		t.Fatalf("unexpected tag-del final traffic: %+v", delTraffic)
	}
	result, err := e.CloseAndDrainTraffic()
	if err != nil {
		t.Fatalf("CloseAndDrainTraffic failed: %v", err)
	}
	closeTraffic := result["tag-close"]
	if len(closeTraffic) != 1 || closeTraffic[0].ID != 2 || closeTraffic[0].Upload != 177 || closeTraffic[0].Download != 288 {
		t.Fatalf("unexpected tag-close final traffic: %+v", closeTraffic)
	}
}

func waitFor(t *testing.T, timeout time.Duration, predicate func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if predicate() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return predicate()
}
