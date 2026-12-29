package v6core

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
)

func TestPDND01ParseReloadSourceID(t *testing.T) {
	var results []reloadResult
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), nil, nil, func(r reloadResult) {
		results = append(results, r)
	})
	p.parseLine("users_reload ok=1 worker=0")
	p.parseLine("users_reload ok=1 pid=42")
	p.parseLine("users_reload ok=0 worker=2 pid=99 reason=bad_file")
	p.parseLine("users_reload ok=1 worker=abc pid=99")
	p.parseLine("users_reload ok=1 worker=1 pid=-1")
	if len(results) != 3 {
		t.Fatalf("got %d results: %#v", len(results), results)
	}
	if results[0].SourceID != "w:0" || !results[0].OK {
		t.Fatalf("r0=%#v", results[0])
	}
	if results[1].SourceID != "p:42" || !results[1].OK {
		t.Fatalf("r1=%#v", results[1])
	}
	if results[2].SourceID != "w:2" || results[2].OK || results[2].Reason != "bad_file" {
		t.Fatalf("r2=%#v", results[2])
	}
}

func TestPDND01ReloadUsersWorkerDedupAndRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	t.Run("duplicate_worker_ok_does_not_satisfy_expected_2", func(t *testing.T) {
		dir := t.TempDir()
		readyFile := filepath.Join(dir, "ready")
		script := filepath.Join(dir, "child.sh")
		body := "#!/bin/sh\n" +
			"count=0\n" +
			"trap 'count=$((count+1)); if [ \"$count\" -eq 1 ]; then echo \"users_reload ok=1 worker=0\" >&2; echo \"users_reload ok=1 worker=0\" >&2; else echo \"users_reload ok=1 worker=0\" >&2; echo \"users_reload ok=1 worker=1\" >&2; fi' HUP\n" +
			"touch \"" + readyFile + "\"\n" +
			"while :; do sleep 1 & wait $!; done\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		red := NewRedactor()
		child, err := startChild(context.Background(), processSpec{
			BinPath:          script,
			UsersPath:        filepath.Join(dir, "users.tab"),
			Workers:          2,
			ParentDeathFD:    false,
			ParentDeathFDSet: true,
			Redactor:         red,
			Logger:           slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.stop(time.Second) }()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := os.Stat(readyFile); err != nil {
			t.Fatalf("child.sh did not become ready: %v", err)
		}

		oldUsers := map[string]core.User{"old-secret-uuid": {ID: 1, UUID: "old-secret-uuid"}}
		oldByID := map[int64]core.User{1: {ID: 1, UUID: "old-secret-uuid"}}
		newUsers := map[string]core.User{"new-secret-uuid": {ID: 2, UUID: "new-secret-uuid"}}
		newByID := map[int64]core.User{2: {ID: 2, UUID: "new-secret-uuid"}}
		oldRaw, _, _ := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoMieru}, usersFromMap(oldUsers))
		_ = os.WriteFile(filepath.Join(dir, "users.tab"), oldRaw, 0600)

		state := &inboundState{
			tag:            "dup-w0",
			dir:            dir,
			spec:           &TranslatedInbound{UsersProto: UsersProtoMieru},
			users:          oldUsers,
			byID:           oldByID,
			usersRaw:       oldRaw,
			process:        child,
			epoch:          1,
			workerDecision: WorkerDecision{Effective: 2},
			reloadNotify:   make(chan reloadResult, 16),
		}
		e := &Engine{
			ctx:      context.Background(),
			logger:   slog.New(slog.DiscardHandler),
			inbounds: map[string]*inboundState{"dup-w0": state},
		}
		child.parser.onReload = func(res reloadResult) { e.commitReload("dup-w0", 1, res) }

		// 用真实 reloadUsers 证明：w:0 连发 2 次 ok=1 不得满足 expected=2，必须等到 w:1 到达才返回。
		var done atomic.Bool
		errCh := make(chan error, 1)
		go func() {
			errCh <- e.reloadUsers(state, newUsers, newByID, usersFromMap(newUsers))
			done.Store(true)
		}()
		time.Sleep(150 * time.Millisecond)
		if done.Load() {
			t.Fatal("reloadUsers returned early on duplicate w:0 ACKs")
		}
		e.commitReload("dup-w0", 1, reloadResult{OK: true, SourceID: "w:1"})
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("reloadUsers failed after w:1 arrived: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("reloadUsers did not complete after w:1 arrived")
		}
	})

	t.Run("reject_triggers_rollback_sighup_and_keeps_union_until_ack", func(t *testing.T) {
		dir := t.TempDir()
		hupFile := filepath.Join(dir, "hup.count")
		readyFile := filepath.Join(dir, "ready")
		script := filepath.Join(dir, "child.sh")
		body := "#!/bin/sh\n" +
			"count=0\n" +
			"trap 'count=$((count+1)); echo \"$count\" > \"" + hupFile + "\"; " +
			"if [ \"$count\" -eq 1 ]; then echo \"users_reload ok=1 worker=0\" >&2; echo \"users_reload ok=0 reason=bad worker=1\" >&2; " +
			"else echo \"users_reload ok=1 worker=0\" >&2; echo \"users_reload ok=1 worker=1\" >&2; fi' HUP\n" +
			"touch \"" + readyFile + "\"\n" +
			"while :; do sleep 1 & wait $!; done\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		red := NewRedactor()
		child, err := startChild(context.Background(), processSpec{
			BinPath:          script,
			UsersPath:        filepath.Join(dir, "users.tab"),
			Workers:          2,
			ParentDeathFD:    false,
			ParentDeathFDSet: true,
			Redactor:         red,
			Logger:           slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.stop(time.Second) }()
		for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(10 * time.Millisecond) {
			if _, statErr := os.Stat(readyFile); statErr == nil {
				break
			}
		}

		oldUsers := map[string]core.User{"oldsecret123": {ID: 1, UUID: "oldsecret123"}}
		oldByID := map[int64]core.User{1: {ID: 1, UUID: "oldsecret123"}}
		newUsers := map[string]core.User{"newsecret456": {ID: 2, UUID: "newsecret456"}}
		newByID := map[int64]core.User{2: {ID: 2, UUID: "newsecret456"}}
		oldRaw, _, _ := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoMieru}, usersFromMap(oldUsers))
		_ = os.WriteFile(filepath.Join(dir, "users.tab"), oldRaw, 0600)

		state := &inboundState{
			tag:            "rb",
			dir:            dir,
			spec:           &TranslatedInbound{UsersProto: UsersProtoMieru},
			users:          oldUsers,
			byID:           oldByID,
			usersRaw:       oldRaw,
			process:        child,
			epoch:          1,
			workerDecision: WorkerDecision{Effective: 2},
			reloadNotify:   make(chan reloadResult, 16),
		}
		e := &Engine{
			ctx:      context.Background(),
			logger:   slog.New(slog.DiscardHandler),
			inbounds: map[string]*inboundState{"rb": state},
		}
		child.parser.onReload = func(res reloadResult) { e.commitReload("rb", 1, res) }

		// 多核遇拒绝严禁二次 SIGHUP 赌迟到 ACK：必须回写 oldRaw、保持并集脱敏并直接停止子进程。
		err = e.reloadUsers(state, newUsers, newByID, usersFromMap(newUsers))
		if err == nil || !strings.Contains(err.Error(), "rejected") {
			t.Fatalf("expected reject error, got %v", err)
		}
		rawHup, _ := os.ReadFile(hupFile)
		if strings.TrimSpace(string(rawHup)) != "1" {
			t.Fatalf("expected only 1 SIGHUP (no retry on multi-worker reject), got %q", string(rawHup))
		}
		gotDisk, _ := os.ReadFile(filepath.Join(dir, "users.tab"))
		if string(gotDisk) != string(oldRaw) {
			t.Fatalf("users.tab not rolled back: got %q", string(gotDisk))
		}
		if child.alive() {
			t.Fatal("child should have been stopped on multi-worker reload reject")
		}
		if strings.Contains(red.Redact("oldsecret123"), "oldsecret123") {
			t.Fatal("old secret was not redacted after rollback")
		}
		if strings.Contains(red.Redact("newsecret456"), "newsecret456") {
			t.Fatal("union redactor must stay intact on multi-worker forced restart")
		}
	})

	t.Run("single_worker_reject_triggers_rollback_sighup_and_shrinks_after_ack", func(t *testing.T) {
		dir := t.TempDir()
		hupFile := filepath.Join(dir, "hup.count")
		script := filepath.Join(dir, "child1.sh")
		body := "#!/bin/sh\n" +
			"count=0\n" +
			"trap 'count=$((count+1)); echo \"$count\" > \"" + hupFile + "\"; " +
			"if [ \"$count\" -eq 1 ]; then echo \"users_reload ok=0 reason=bad worker=0\" >&2; " +
			"else echo \"users_reload ok=1 worker=0\" >&2; fi' HUP\n" +
			"while :; do sleep 1; done\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		red := NewRedactor()
		child, err := startChild(context.Background(), processSpec{
			BinPath: script, UsersPath: filepath.Join(dir, "users.tab"), Workers: 1,
			ParentDeathFD: false, ParentDeathFDSet: true, Redactor: red, Logger: slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.stop(time.Second) }()

		oldUsers := map[string]core.User{"oldsecret123": {ID: 1, UUID: "oldsecret123"}}
		oldByID := map[int64]core.User{1: {ID: 1, UUID: "oldsecret123"}}
		newUsers := map[string]core.User{"newsecret456": {ID: 2, UUID: "newsecret456"}}
		newByID := map[int64]core.User{2: {ID: 2, UUID: "newsecret456"}}
		oldRaw, _, _ := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoMieru}, usersFromMap(oldUsers))
		_ = os.WriteFile(filepath.Join(dir, "users.tab"), oldRaw, 0600)

		state := &inboundState{
			tag: "rb1", dir: dir, spec: &TranslatedInbound{UsersProto: UsersProtoMieru},
			users: oldUsers, byID: oldByID, usersRaw: oldRaw, process: child,
			epoch: 1, workerDecision: WorkerDecision{Effective: 1}, reloadNotify: make(chan reloadResult, 16),
		}
		e := &Engine{ctx: context.Background(), logger: slog.New(slog.DiscardHandler), inbounds: map[string]*inboundState{"rb1": state}}
		child.parser.onReload = func(res reloadResult) { e.commitReload("rb1", 1, res) }

		err = e.reloadUsers(state, newUsers, newByID, usersFromMap(newUsers))
		if err == nil || !strings.Contains(err.Error(), "rejected") {
			t.Fatalf("expected reject error, got %v", err)
		}
		rawHup, _ := os.ReadFile(hupFile)
		if strings.TrimSpace(string(rawHup)) != "2" {
			t.Fatalf("expected 2 SIGHUPs on single-worker reject, got %q", string(rawHup))
		}
		if !strings.Contains(red.Redact("newsecret456"), "newsecret456") {
			t.Fatal("expected union redactor to shrink after single-worker confirmed rollback ACK")
		}
	})

	t.Run("rollback_timeout_keeps_union_redactor_and_stops_child", func(t *testing.T) {
		dir := t.TempDir()
		script := filepath.Join(dir, "child.sh")
		body := "#!/bin/sh\ntrap '' HUP\nwhile :; do sleep 1; done\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		red := NewRedactor()
		child, err := startChild(context.Background(), processSpec{
			BinPath:          script,
			UsersPath:        filepath.Join(dir, "users.tab"),
			Workers:          1,
			ParentDeathFD:    false,
			ParentDeathFDSet: true,
			Redactor:         red,
			Logger:           slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.stop(time.Second) }()

		red.SetSecrets([]string{"oldsecret123", "newsecret456"})
		oldRaw := []byte("user\t1\toldsecret123\n")
		_ = os.WriteFile(filepath.Join(dir, "users.tab"), oldRaw, 0600)
		state := &inboundState{
			tag:            "rb-to",
			dir:            dir,
			spec:           &TranslatedInbound{UsersProto: UsersProtoMieru},
			usersRaw:       oldRaw,
			process:        child,
			epoch:          1,
			workerDecision: WorkerDecision{Effective: 1},
			reloadNotify:   make(chan reloadResult, 16),
		}
		e := &Engine{
			ctx:      context.Background(),
			logger:   slog.New(slog.DiscardHandler),
			inbounds: map[string]*inboundState{"rb-to": state},
		}
		restored := false
		e.rollbackAndConfirmUsers(state, child, oldRaw, func() { restored = true }, 1)
		if restored {
			t.Fatal("restore must not run when rollback ACK timed out")
		}
		if child.alive() {
			t.Fatal("child should have been stopped on rollback timeout")
		}
		if strings.Contains(red.Redact("newsecret456"), "newsecret456") {
			t.Fatal("union redactor must stay intact on rollback timeout")
		}
	})
}

func TestPDND02StructuredQueuePreservesOrderUnderLogFlood(t *testing.T) {
	var got []trafficSnapshot
	var mu sync.Mutex
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) {
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
	}, nil, nil)
	pr, pw := io.Pipe()
	p.start(pr)

	go func() {
		defer pw.Close()
		for i := 0; i < 6000; i++ {
			_, _ = fmt.Fprintf(pw, "noisy ordinary log line %d\n", i)
		}
		_, _ = fmt.Fprintln(pw, "user_traffic_snap_begin seq=1 count=3 dropped=0 worker=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap user_id=1 gen=1 up=10 down=20 final=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap user_id=2 gen=1 up=30 down=40 final=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap user_id=3 gen=1 up=50 down=60 final=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap_end seq=1")
		for i := 0; i < 6000; i++ {
			_, _ = fmt.Fprintf(pw, "trailing ordinary log line %d\n", i)
		}
	}()

	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("parser did not finish")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || len(got[0].Rows) != 3 || got[0].Rows[2].UID != 3 {
		t.Fatalf("unexpected snapshots: %#v", got)
	}
	p.discardTraffic("t")
	p.discardOnline("o")
	p.discardDefense("d")
	if p.discardedTraffic.Load() != 1 || p.discardedOnline.Load() != 1 || p.discardedDefense.Load() != 1 {
		t.Fatalf("category counters mismatch: t=%d o=%d d=%d", p.discardedTraffic.Load(), p.discardedOnline.Load(), p.discardedDefense.Load())
	}
	if p.discarded.Load() < 3 {
		t.Fatalf("total discarded=%d", p.discarded.Load())
	}
}

func TestPDND03ApplyInboundFailureRollsBackOldInbound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	goodBin := helperScript(t)
	e := NewEngine(Options{BinPath: goodBin, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	port := testPort(t)
	cfg := testConfig(port)
	users := []core.User{{ID: 1, UUID: "user-one"}}
	if err := e.ApplyInboundWithUsers(cfg, nil, users); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.inbounds[cfg.Tag].pending[1] = core.UserTraffic{ID: 1, Upload: 123, Download: 456}
	oldDir := e.inbounds[cfg.Tag].dir
	e.mu.Unlock()

	// 制造新入站启动失败（使用按端口拒绝启动的包装脚本），验证自动回滚旧入站且不丢 carryPending。
	badPort := testPort(t)
	badCfg := testConfig(badPort)
	wrapper := filepath.Join(t.TempDir(), "fail-port.sh")
	body := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		fmt.Sprintf("  case \"$a\" in *:%d) exit 42 ;; esac\n", badPort) +
		"done\n" +
		"exec '" + strings.ReplaceAll(goodBin, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	e.opts.BinPath = wrapper

	err := e.ApplyInboundWithUsers(badCfg, nil, users)
	var applyErr *core.ConfigApplyError
	if err == nil || !errorsAs(err, &applyErr) || !applyErr.PreviousPreserved {
		t.Fatalf("expected ConfigApplyError{PreviousPreserved:true}, got %#v (%v)", err, err)
	}
	if err := e.InboundReady(cfg.Tag); err != nil {
		t.Fatalf("old inbound should be preserved and ready: %v", err)
	}
	if _, statErr := os.Stat(oldDir); statErr != nil {
		t.Fatalf("old dir should be preserved: %v", statErr)
	}
	e.mu.Lock()
	pending := e.inbounds[cfg.Tag].pending[1]
	e.mu.Unlock()
	if pending.Upload != 123 || pending.Download != 456 {
		t.Fatalf("carryPending lost on rollback: %#v", pending)
	}
}

func errorsAs(err error, target **core.ConfigApplyError) bool {
	if err == nil {
		return false
	}
	v, ok := err.(*core.ConfigApplyError)
	if !ok {
		return false
	}
	*target = v
	return true
}

func TestPDND04TrafficAndOnlineWaitDistinctSourcesAndContextCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "w4.sh")
	body := "#!/bin/sh\n" +
		"trap 'for i in 0 1 2 3; do " +
		"echo \"user_traffic_snap_begin seq=1 count=1 dropped=0 worker=$i\" >&2; " +
		"echo \"user_traffic_snap user_id=1 gen=1 up=10 down=20 final=0\" >&2; " +
		"echo \"user_traffic_snap_end seq=1\" >&2; done' WINCH\n" +
		"trap 'for i in 0 1 2 3; do " +
		"echo \"user_online_begin seq=1 users=1 devices=1 worker=$i\" >&2; " +
		"echo \"user_online user_id=1 device=203.0.113.$((i+1)) conns=1 source=main\" >&2; " +
		"echo \"user_online_end seq=1\" >&2; done' URG\n" +
		"echo ready >&2\n" +
		"while :; do sleep 1 & wait $!; done\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	state := &inboundState{
		tag:                 "w4",
		epoch:               1,
		workerDecision:      WorkerDecision{Effective: 4},
		byID:                map[int64]core.User{1: {ID: 1}},
		lastSeenBySource:    make(map[string]map[uint64]seenTraffic),
		endedBySource:       make(map[string]map[uint64]uint64),
		pending:             make(map[uint64]core.UserTraffic),
		online:              make(map[int64][]string),
		trafficSourceNotify: make(chan sourceNotify, notifyChanCap(4)),
		onlineSourceNotify:  make(chan sourceNotify, notifyChanCap(4)),
	}
	e := &Engine{
		ctx:      context.Background(),
		logger:   slog.New(slog.DiscardHandler),
		inbounds: map[string]*inboundState{"w4": state},
	}
	child, err := startChild(context.Background(), processSpec{
		BinPath:          script,
		Workers:          4,
		ParentDeathFD:    false,
		ParentDeathFDSet: true,
		Logger:           slog.New(slog.DiscardHandler),
		Epoch:            1,
		OnTraffic:        func(s trafficSnapshot) { e.commitTraffic("w4", 1, s) },
		OnOnline:         func(s onlineSnapshot) { e.commitOnline("w4", 1, s) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.stop(time.Second) }()
	e.mu.Lock()
	state.process = child
	e.mu.Unlock()
	// 等待 shell 脚本注册完 trap 再发信号。
	time.Sleep(150 * time.Millisecond)

	// 验证多核忽略空 sourceID（不准匿名帧凑数），且重复 w:0 不提前返回。
	anonCh := make(chan sourceNotify, 8)
	anonCh <- sourceNotify{seq: 1, sourceID: ""}
	anonCh <- sourceNotify{seq: 2, sourceID: ""}
	if got := waitSourceACKs(context.Background(), anonCh, 2, 60*time.Millisecond); got != 0 {
		t.Fatalf("multi-worker waitSourceACKs counted anonymous frames: got=%d", got)
	}
	ch := make(chan sourceNotify, 16)
	var done atomic.Bool
	go func() {
		waitSourceACKs(context.Background(), ch, 4, 2*time.Second)
		done.Store(true)
	}()
	for i := 0; i < 4; i++ {
		ch <- sourceNotify{seq: uint64(i + 1), sourceID: "w:0"}
	}
	time.Sleep(50 * time.Millisecond)
	if done.Load() {
		t.Fatal("waitSourceACKs returned early on duplicate w:0")
	}
	ch <- sourceNotify{seq: 5, sourceID: "w:1"}
	ch <- sourceNotify{seq: 6, sourceID: "w:2"}
	ch <- sourceNotify{seq: 7, sourceID: "w:3"}
	time.Sleep(50 * time.Millisecond)
	if !done.Load() {
		t.Fatal("waitSourceACKs did not finish after w:0..w:3")
	}

	// 验证 ctx 取消立返。
	cctx, ccancel := context.WithCancel(context.Background())
	start := time.Now()
	go func() {
		time.Sleep(30 * time.Millisecond)
		ccancel()
	}()
	waitSourceACKs(cctx, make(chan sourceNotify, 4), 4, 2*time.Second)
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("waitSourceACKs did not return promptly on cancel: %s", time.Since(start))
	}

	gotTraffic, err := e.GetTraffic("w4")
	if err != nil || len(gotTraffic) != 1 || gotTraffic[0].Upload != 40 || gotTraffic[0].Download != 80 {
		t.Fatalf("traffic=%#v err=%v", gotTraffic, err)
	}
	gotOnline := e.OnlineIPs("w4")
	if len(gotOnline[1]) != 4 {
		t.Fatalf("online=%#v", gotOnline)
	}
}

func TestPDND06OversizedStderrLineDoesNotBreakPipe(t *testing.T) {
	var got []trafficSnapshot
	p := newStderrParser(1, noopRedactor{}, slog.New(slog.DiscardHandler), func(s trafficSnapshot) {
		got = append(got, s)
	}, nil, nil)
	pr, pw := io.Pipe()
	p.start(pr)

	go func() {
		defer pw.Close()
		junk := make([]byte, 1600*1024)
		for i := range junk {
			junk[i] = 'x'
		}
		junk[len(junk)-1] = '\n'
		_, _ = pw.Write(junk)
		_, _ = fmt.Fprintln(pw, "user_traffic_snap_begin seq=1 count=1 dropped=0 worker=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap user_id=42 gen=1 up=7 down=9 final=0")
		_, _ = fmt.Fprintln(pw, "user_traffic_snap_end seq=1")
	}()

	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("parser did not finish")
	}
	if p.discarded.Load() == 0 {
		t.Fatal("expected oversized line to increment discarded")
	}
	if len(got) != 1 || len(got[0].Rows) != 1 || got[0].Rows[0].UID != 42 {
		t.Fatalf("valid frame after oversized line lost: %#v", got)
	}
}

func TestPDND07StopReturnsBoundedWhenGrandchildHoldsStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "leak.sh")
	body := "#!/bin/sh\nsleep 30 &\nwhile :; do sleep 1; done\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	child, err := startChild(context.Background(), processSpec{
		BinPath:          script,
		ParentDeathFD:    false,
		ParentDeathFDSet: true,
		Logger:           slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = child.stop(200 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("child.stop hung on grandchild stderr: %s", elapsed)
	}
	_ = exec.Command("true").Run()
}

func TestPDND08RepeatedStartPreservesRootDir(t *testing.T) {
	e := NewEngine(Options{
		BinPath:     os.Args[0],
		StateDir:    t.TempDir(),
		ProbeABI:    false,
		ProbeABISet: true,
	})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	marker := filepath.Join(e.root, "keep-me")
	if err := os.WriteFile(marker, []byte("alive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "alive" {
		t.Fatalf("repeated Start wiped running state dir: data=%q err=%v", string(data), err)
	}
}

func TestDefenseObserveToEnforceBeforeFirstRuleAppliesLive(t *testing.T) {
	dir := t.TempDir()
	wrapper := makeDefenseHelperWrapper(t, dir)
	e := NewEngine(Options{BinPath: wrapper, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	// 复现真实面板默认启动流程：先 monitor 模式启动入站（无 --defense-bundle），
	// 再切 enforce（此时尚无规则），随后下发第一条规则包，必须热重载成功。
	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{
		Mode: "monitor", Level2: "monitor", Level3: "monitor", Level4: "monitor", Level5: "monitor", Revision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	state := &inboundState{
		tag: "node-a", dir: dir,
		spec:                &TranslatedInbound{UsersProto: UsersProtoMieru, Network: "tcp", ListenIP: "127.0.0.1", Port: 0},
		usersRaw:            []byte(""),
		epoch:               1,
		workerDecision:      WorkerDecision{Effective: 1},
		reloadNotify:        make(chan reloadResult, 16),
		defenseReloadNotify: make(chan defenseReloadResult, 16),
	}
	e.mu.Lock()
	e.inbounds["node-a"] = state
	e.mu.Unlock()
	if err := e.startInbound(state, filepath.Join(dir, "users.tab")); err != nil {
		t.Fatal(err)
	}
	waitDefenseHelperStarts(t, dir, 1)
	_ = os.WriteFile(filepath.Join(dir, "emit_users_reload"), []byte("1"), 0600)
	if args, _ := os.ReadFile(filepath.Join(dir, "last_args")); strings.Contains(string(args), "--defense-bundle") {
		t.Fatalf("observe mode should omit --defense-bundle, got: %s", string(args))
	}

	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{
		Mode: "enforce", Level2: "enforce", Level3: "enforce", Level4: "enforce", Level5: "enforce", Revision: 2,
	}); err != nil {
		t.Fatalf("switch observe->enforce failed: %v", err)
	}
	waitDefenseHelperStarts(t, dir, 2)
	if args, _ := os.ReadFile(filepath.Join(dir, "last_args")); !strings.Contains(string(args), "--defense-bundle") {
		t.Fatalf("enforce mode must restart child with --defense-bundle, got: %s", string(args))
	}

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg1 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.22/32"), TTL: 5 * time.Minute, ID: 1}},
	})
	if _, err := e.ApplyPanelRules("p", pkg1); err != nil {
		t.Fatalf("first ApplyPanelRules after observe->enforce failed: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "cur_seq")); strings.TrimSpace(string(b)) != "1" || state.defenseAppliedSeq != 1 {
		t.Fatalf("expected seq=1 applied, cur_seq=%q applied=%d", strings.TrimSpace(string(b)), state.defenseAppliedSeq)
	}
}
