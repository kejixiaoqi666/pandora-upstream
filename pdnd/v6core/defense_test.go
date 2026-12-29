package v6core

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

// TestDefenseChildHelper 模拟真实 node_defense.rt 的单调序号校验与启动快照确认行为。
// 通过 wrapper 脚本设置 TEST_DEFENSE_CHILD=1 与 TEST_DEFENSE_STATE_DIR 后触发。
func TestDefenseChildHelper(t *testing.T) {
	if os.Getenv("TEST_DEFENSE_CHILD") != "1" {
		return
	}
	stateDir := os.Getenv("TEST_DEFENSE_STATE_DIR")
	args := os.Args
	bundlePath := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--defense-bundle" {
			bundlePath = args[i+1]
		} else if args[i] == "--users-file" && args[i+1] != "" {
			stateDir = filepath.Dir(args[i+1])
		}
	}
	_ = os.WriteFile(filepath.Join(stateDir, "last_args"), []byte(strings.Join(args, " ")), 0600)
	bumpCount := func(name string) {
		p := filepath.Join(stateDir, name)
		b, _ := os.ReadFile(p)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		_ = os.WriteFile(p, []byte(strconv.Itoa(n+1)), 0600)
	}

	curSeq := uint64(0)
	loadBundle := func(isStartup bool) {
		if isStartup {
			if bundlePath == "" {
				_ = os.WriteFile(filepath.Join(stateDir, "cur_seq"), []byte("0"), 0600)
				return
			}
			if _, err := os.Stat(bundlePath); errors.Is(err, os.ErrNotExist) {
				_ = os.WriteFile(filepath.Join(stateDir, "cur_seq"), []byte("0"), 0600)
				return
			}
		}
		if m, err := os.ReadFile(filepath.Join(stateDir, "mode")); err == nil && strings.TrimSpace(string(m)) == "breaker" {
			_ = os.Remove(filepath.Join(stateDir, "mode"))
			fmt.Fprintf(os.Stderr, "defense_reload ok=0 reason=breaker_tripped worker=0\n")
			return
		}
		raw, err := os.ReadFile(bundlePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "defense_reload ok=0 reason=read_failed worker=0\n")
			return
		}
		var env nodev1.DefenseRules
		if err := proto.Unmarshal(raw, &env); err != nil {
			fmt.Fprintf(os.Stderr, "defense_reload ok=0 reason=bad_proto worker=0\n")
			return
		}
		b, err := defrules.Decode(env.GetBundle())
		if err != nil {
			fmt.Fprintf(os.Stderr, "defense_reload ok=0 reason=bad_bundle worker=0\n")
			return
		}
		if isStartup {
			if m, err := os.ReadFile(filepath.Join(stateDir, "startup_bad_seq")); err == nil && strings.TrimSpace(string(m)) == "1" {
				fmt.Fprintf(os.Stderr, "defense_reload ok=1 seq=%d rules=%d deny=%d grey=0 key_id=%s worker=0\n", b.Seq+99, len(b.Rules), len(b.Rules), env.GetKeyId())
				return
			}
		}
		// 强制单调序号检查：seq <= curSeq 一律返回 stale_seq，与真实 node_defense.rt 一致。
		if b.Seq <= curSeq {
			fmt.Fprintf(os.Stderr, "defense_reload ok=0 reason=stale_seq worker=0\n")
			return
		}
		curSeq = b.Seq
		_ = os.WriteFile(filepath.Join(stateDir, "cur_seq"), []byte(strconv.FormatUint(curSeq, 10)), 0600)
		fmt.Fprintf(os.Stderr, "defense_reload ok=1 seq=%d rules=%d deny=%d grey=0 key_id=%s worker=0\n", curSeq, len(b.Rules), len(b.Rules), env.GetKeyId())
	}

	hupCh := make(chan os.Signal, 8)
	termCh := make(chan os.Signal, 2)
	signal.Notify(hupCh, syscall.Signal(1))
	signal.Notify(termCh, syscall.SIGTERM, syscall.SIGINT)
	loadBundle(true)
	bumpCount("starts")
	for {
		select {
		case <-hupCh:
			bumpCount("hup_count")
			loadBundle(false)
			if m, _ := os.ReadFile(filepath.Join(stateDir, "fail_users_reload")); strings.TrimSpace(string(m)) == "1" {
				fmt.Fprintf(os.Stderr, "users_reload ok=0 reason=bad worker=0\n")
			} else if m, _ := os.ReadFile(filepath.Join(stateDir, "emit_users_reload")); strings.TrimSpace(string(m)) == "1" {
				delayPath := filepath.Join(stateDir, "users_reload_delay_ms")
				if dRaw, err := os.ReadFile(delayPath); err == nil {
					_ = os.Remove(delayPath)
					if ms, convErr := strconv.Atoi(strings.TrimSpace(string(dRaw))); convErr == nil && ms > 0 {
						go func() {
							time.Sleep(time.Duration(ms) * time.Millisecond)
							fmt.Fprintf(os.Stderr, "users_reload ok=1 worker=0\n")
						}()
						continue
					}
				}
				fmt.Fprintf(os.Stderr, "users_reload ok=1 worker=0\n")
			}
		case <-termCh:
			os.Exit(0)
		}
	}
}

func makeDefenseHelperWrapper(t *testing.T, stateDir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("real signal helper requires Unix")
	}
	wrapper := filepath.Join(stateDir, "defense-helper.sh")
	body := fmt.Sprintf("#!/bin/sh\nexport TEST_DEFENSE_CHILD=1\nexport TEST_DEFENSE_STATE_DIR='%s'\nexec '%s' -test.run='^TestDefenseChildHelper$' -- \"$@\"\n",
		strings.ReplaceAll(stateDir, "'", "'\\''"),
		strings.ReplaceAll(os.Args[0], "'", "'\\''"),
	)
	if err := os.WriteFile(wrapper, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func waitDefenseHelperStarts(t *testing.T, dir string, minStarts int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join(dir, "starts"))
		if err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil && n >= minStarts {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("defense helper in %s did not reach starts>=%d within 5s", dir, minStarts)
}

func newTestRuleSigner(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, defrules.KeyID(pub)
}

func signTestBundle(t *testing.T, pub ed25519.PublicKey, priv ed25519.PrivateKey, keyID string, b defrules.Bundle) core.PanelDefenseRules {
	t.Helper()
	raw, err := defrules.Encode(b)
	if err != nil {
		t.Fatal(err)
	}
	return core.PanelDefenseRules{
		Bundle:    raw,
		Signature: defrules.Sign(priv, raw),
		KeyID:     keyID,
		PublicKey: pub,
	}
}

func TestDefenseStderrParserValidAndMalformed(t *testing.T) {
	var snaps []defenseSnapshot
	var reloads []defenseReloadResult
	p := newStderrParser(5, noopRedactor{}, slog.New(slog.DiscardHandler), nil, nil, nil)
	p.onDefense = func(s defenseSnapshot) { snaps = append(snaps, s) }
	p.onDefenseReload = func(r defenseReloadResult) { reloads = append(reloads, r) }

	p.parseLine("defense_snap_begin seq=1 start_ms=1000 end_ms=2000 count=2 dropped=3 rules_seq=9 rules_active=4 rules_rejected=1 rule_drops=5 would_rule_drop=6 grey_applied=7 would_grey=8 worker=0")
	p.parseLine("defense_bucket src=198.51.100.1 sc=1 detail=3 count=12 first_ms=1001 last_ms=1999 level=2 auth=0 obs=0 pp=4 psame=2 pseq=1 inbound=vless-reality")
	p.parseLine("defense_bucket src=2001:db8:: sc=7 detail=8 count=5 first_ms=1100 last_ms=1900 level=1 auth=1 obs=1 pp=0 psame=0 pseq=0 inbound=vless-reality")
	p.parseLine("defense_snap_end seq=1")
	p.parseLine("defense_reload ok=1 seq=9 rules=4 deny=3 grey=1 key_id=0123456789abcdef worker=0")
	p.parseLine("defense_reload ok=0 reason=breaker_tripped pid=77")

	if len(snaps) != 1 || snaps[0].Seq != 1 || snaps[0].Dropped != 3 || snaps[0].RulesActive != 4 || snaps[0].RuleDrops != 5 || len(snaps[0].Rows) != 2 {
		t.Fatalf("unexpected snaps: %#v", snaps)
	}
	if len(reloads) != 2 || !reloads[0].OK || reloads[0].Seq != 9 || reloads[0].SourceID != "w:0" {
		t.Fatalf("unexpected reloads[0]: %#v", reloads)
	}
	if reloads[1].OK || reloads[1].Reason != "breaker_tripped" || reloads[1].SourceID != "p:77" {
		t.Fatalf("unexpected reloads[1]: %#v", reloads)
	}

	beforeDisc := p.discardedDefense.Load()
	p.parseLine("defense_snap_begin seq=1 start_ms=1 end_ms=2 count=0 dropped=0 rules_seq=0 rules_active=0 rules_rejected=0 rule_drops=0 would_rule_drop=0 grey_applied=0 would_grey=0 worker=0")
	p.parseLine("defense_snap_end seq=1")
	p.parseLine("defense_snap_begin seq=2 start_ms=1 end_ms=2 count=1 dropped=0 rules_seq=0 rules_active=0 rules_rejected=0 rule_drops=0 would_rule_drop=0 grey_applied=0 would_grey=0 worker=0")
	p.parseLine("defense_bucket src=not-an-ip sc=1 detail=1 count=1 first_ms=1 last_ms=2 level=0 auth=0 obs=0 pp=0 psame=0 pseq=0 inbound=vless")
	p.parseLine("defense_snap_end seq=2")
	p.parseLine("defense_snap_begin seq=3 start_ms=1 end_ms=2 count=1 dropped=0 rules_seq=0 rules_active=0 rules_rejected=0 rule_drops=0 would_rule_drop=0 grey_applied=0 would_grey=0 worker=0")
	p.parseLine("defense_snap_abort")
	p.parseLine("defense_reload ok=2 worker=0")
	p.parseLine("defense_reload ok=1 worker=bad")
	if len(snaps) != 1 || len(reloads) != 2 || p.discardedDefense.Load() <= beforeDisc {
		t.Fatalf("malformed frames check failed: snaps=%d reloads=%d disc=%d->%d", len(snaps), len(reloads), beforeDisc, p.discardedDefense.Load())
	}
}

func TestWaitDefenseReloadACKsStrictRulesAndSanitizeFileErr(t *testing.T) {
	p := &childProcess{done: make(chan struct{})}
	// stale_seq 严禁计为成功。
	ch := make(chan defenseReloadResult, 4)
	ch <- defenseReloadResult{OK: false, Reason: "stale_seq", SourceID: "w:0"}
	if err, _ := waitDefenseReloadACKs(context.Background(), p, ch, 1, 5, 200*time.Millisecond); !errors.Is(err, defrules.ErrStale) {
		t.Fatalf("expected ErrStale on stale_seq, got %v", err)
	}
	// 多核严禁把空 SourceID 计作成功。
	ch2 := make(chan defenseReloadResult, 4)
	ch2 <- defenseReloadResult{OK: true, Seq: 5, SourceID: ""}
	ch2 <- defenseReloadResult{OK: true, Seq: 5, SourceID: ""}
	if err, _ := waitDefenseReloadACKs(context.Background(), p, ch2, 2, 5, 100*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout on anonymous multi-worker ACKs, got %v", err)
	}
	// sanitizeFileErr 剥除绝对路径。
	got := sanitizeFileErr(&os.PathError{Op: "open", Path: "/secret/dir/users.tab", Err: os.ErrPermission})
	if strings.Contains(got, "/secret/dir") || !strings.Contains(got, "open:") {
		t.Fatalf("path leaked in sanitized err: %q", got)
	}
}

func TestApplyPanelDefenseModesAndRevision(t *testing.T) {
	e := NewEngine(Options{StateDir: t.TempDir()})
	if err := e.ApplyPanelDefense("panel-a", core.PanelDefenseSettings{
		Revision: 5, Mode: "enforce", Level2: "monitor", Level3: "enforce", Level4: "off", Level5: "enforce",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.ApplyPanelDefense("panel-a", core.PanelDefenseSettings{
		Revision: 5, Mode: "bogus", Level2: "off", Level3: "off", Level4: "off", Level5: "off",
	}); err == nil {
		t.Fatal("expected invalid mode error")
	}
	if err := e.ApplyPanelDefense("panel-a", core.PanelDefenseSettings{
		Revision: 3, Mode: "off", Level2: "off", Level3: "off", Level4: "off", Level5: "off",
	}); err != nil {
		t.Fatal(err)
	}
	w := e.DrainDefenseWindow("panel-a", time.Unix(100, 0))
	if w.Stats.Mode != "enforce" || w.Stats.AppliedSettingsRevision != 5 {
		t.Fatalf("stats=%#v", w.Stats)
	}
	if w.Stats.EffectiveLevels != "L2=monitor,L3=enforce,L4=off,L5=enforce" {
		t.Fatalf("effective=%q", w.Stats.EffectiveLevels)
	}
}

func TestApplyPanelRulesCryptoTOFUAndDelta(t *testing.T) {
	e := NewEngine(Options{StateDir: t.TempDir()})
	pub, priv, keyID := newTestRuleSigner(t)
	pub2, priv2, keyID2 := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)

	snap := defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{
			{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: 10 * time.Minute, ID: 1},
			{Op: defrules.Grey, Level: defrules.LevelDegrade, Prefix: netip.MustParsePrefix("203.0.113.0/24"), TTL: 5 * time.Minute, ID: 2},
		},
	}
	pkg := signTestBundle(t, pub, priv, keyID, snap)
	res, err := e.ApplyPanelRules("p1", pkg)
	if err != nil || res.Seq != 1 || res.Rules != 2 {
		t.Fatalf("snap res=%#v err=%v", res, err)
	}
	// RulesActive 仅计未过期有效 Deny 规则（不含灰名单）。
	if got := e.DrainDefenseWindow("p1", now).Stats.RulesActive; got != 1 {
		t.Fatalf("expected RulesActive=1, got %d", got)
	}

	tampered := pkg
	tampered.Bundle = append([]byte(nil), pkg.Bundle...)
	tampered.Bundle[len(tampered.Bundle)-1] ^= 0x01
	if _, err := e.ApplyPanelRules("p1", tampered); err == nil {
		t.Fatal("expected tampered bundle rejected")
	}
	if _, err := e.ApplyPanelRules("p1", signTestBundle(t, pub2, priv2, keyID2, snap)); err == nil {
		t.Fatal("expected key change rejected")
	}
	if _, err := e.ApplyPanelRules("p1", signTestBundle(t, pub, priv2, keyID, snap)); err == nil {
		t.Fatal("expected bad signature rejected")
	}
	beforeRej := e.DrainDefenseWindow("p1", now).Stats.RulesRejected
	if _, err := e.ApplyPanelRules("p1", pkg); err != defrules.ErrStale {
		t.Fatalf("expected ErrStale, got %v", err)
	}
	if afterRej := e.DrainDefenseWindow("p1", now.Add(time.Second)).Stats.RulesRejected; afterRej != beforeRej {
		t.Fatalf("stale seq must not increment RulesRejected: before=%d after=%d", beforeRej, afterRej)
	}
	goodDelta := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Delta, Seq: 2, BaseSeq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Remove, ID: 1}},
	})
	goodDelta.PublicKey, goodDelta.KeyID = nil, ""
	res, err = e.ApplyPanelRules("p1", goodDelta)
	if err != nil || res.Seq != 2 || res.Rules != 1 || res.Removed != 1 {
		t.Fatalf("delta res=%#v err=%v", res, err)
	}
	if got := e.DrainDefenseWindow("p1", now).Stats.RulesActive; got != 0 {
		t.Fatalf("expected RulesActive=0 after removing deny rule, got %d", got)
	}
}

func TestApplyPanelRulesRestartRollbackAndModeToggle(t *testing.T) {
	dir := t.TempDir()
	wrapper := makeDefenseHelperWrapper(t, dir)
	e := NewEngine(Options{BinPath: wrapper, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	state := &inboundState{
		tag:                 "node-a",
		dir:                 dir,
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

	readFileInt := func(name string) int {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg1 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: 5 * time.Minute, ID: 1}},
	})
	_ = os.WriteFile(filepath.Join(dir, "emit_users_reload"), []byte("1"), 0600)
	if _, err := e.ApplyPanelRules("p", pkg1); err != nil {
		t.Fatalf("pkg1 failed: %v", err)
	}
	// 同一次 SIGHUP 连带触发的 users_reload 行必须在释放 reloadMu 前被排空。
	if len(state.reloadNotify) != 0 {
		t.Fatalf("trailing users_reload not drained: len=%d", len(state.reloadNotify))
	}
	env1, err := os.ReadFile(filepath.Join(dir, defenseBundleFilename))
	if err != nil || len(env1) == 0 {
		t.Fatalf("bundle file missing: %v", err)
	}
	startsAfterPkg1 := readFileInt("starts")

	// pkg2 触发 breaker_tripped：必须恢复 env1 并重启子进程真正回到 seq=1（而非高序号降级）。
	pkg2 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 2, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("203.0.113.0/24"), TTL: 5 * time.Minute, ID: 2}},
	})
	_ = os.WriteFile(filepath.Join(dir, "mode"), []byte("breaker"), 0600)
	if _, err := e.ApplyPanelRules("p", pkg2); err == nil || !strings.Contains(err.Error(), "breaker_tripped") {
		t.Fatalf("expected breaker_tripped, got %v", err)
	}
	if gotStarts := readFileInt("starts"); gotStarts <= startsAfterPkg1 {
		t.Fatalf("expected child restart on rollback: before=%d after=%d", startsAfterPkg1, gotStarts)
	}
	if curSeq := readFileInt("cur_seq"); curSeq != 1 {
		t.Fatalf("expected restarted child at seq=1, got %d", curSeq)
	}
	envAfter, _ := os.ReadFile(filepath.Join(dir, defenseBundleFilename))
	if string(envAfter) != string(env1) {
		t.Fatal("defense_bundle.pb was not rolled back after breaker_tripped")
	}

	// 即使子进程快照也上报 rules_rejected=1，统计不得双计。
	e.mu.Lock()
	curEpoch := state.epoch
	e.mu.Unlock()
	e.commitDefense("node-a", curEpoch, defenseSnapshot{Epoch: curEpoch, Seq: 1, SourceID: "w:0", RulesRejected: 1})
	w := e.DrainDefenseWindow("p", now)
	if w.Stats.AppliedRulesSeq != 1 || w.Stats.RulesRejected != 1 || w.Stats.BreakerTrips != 1 {
		t.Fatalf("stats=%#v", w.Stats)
	}

	// 开关切至 monitor：必须删 defense_bundle.pb 并重启子进程（保留 --defense-telemetry），seq 归 0。
	startsBeforeMon := readFileInt("starts")
	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{Revision: 1, Mode: "monitor", Level2: "monitor", Level3: "monitor", Level4: "monitor", Level5: "monitor"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, defenseBundleFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bundle removed on monitor mode, err=%v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readFileInt("starts") > startsBeforeMon && readFileInt("cur_seq") == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if argsRaw, _ := os.ReadFile(filepath.Join(dir, "last_args")); !strings.Contains(string(argsRaw), "--defense-telemetry") ||
		strings.Contains(string(argsRaw), "--defense-bundle") ||
		strings.Contains(string(argsRaw), "--defense-pin-pubkey") {
		t.Fatalf("unexpected monitor args: %s", string(argsRaw))
	}
	if curSeq := readFileInt("cur_seq"); curSeq != 0 {
		t.Fatalf("expected cur_seq=0 in monitor mode, got %d", curSeq)
	}

	// 切回 enforce：若快照未过期应自动恢复并重启到 seq=1。
	if err := e.ApplyPanelDefense("p", core.PanelDefenseSettings{Revision: 2, Mode: "enforce", Level2: "off", Level3: "off", Level4: "enforce", Level5: "off"}); err != nil {
		t.Fatal(err)
	}
	if curSeq := readFileInt("cur_seq"); curSeq != 1 {
		t.Fatalf("expected cur_seq=1 after restoring enforce, got %d", curSeq)
	}

	// 模拟已过期规则 + 启动 ACK seq 不匹配：过期不复活；ACK 错则删坏文件、停半成品子进程并置 appliedSeq=0。
	dm := e.defenseMgr()
	dm.mu.Lock()
	dm.getOrCreateLocked("p").chainMinExpiry = time.Now().Add(-time.Second)
	dm.mu.Unlock()
	e.applyMu.Lock()
	state.reloadMu.Lock()
	_ = e.restartInboundProcessLocked(state)
	state.reloadMu.Unlock()
	e.applyMu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, defenseBundleFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired rules must not resurrect bundle, err=%v", err)
	}

	dm.mu.Lock()
	dm.getOrCreateLocked("p").chainMinExpiry = time.Now().Add(time.Minute)
	dm.mu.Unlock()
	_ = os.WriteFile(filepath.Join(dir, "startup_bad_seq"), []byte("1"), 0600)
	e.applyMu.Lock()
	state.reloadMu.Lock()
	restartErr := e.restartInboundProcessLocked(state)
	state.reloadMu.Unlock()
	e.applyMu.Unlock()
	if restartErr == nil {
		t.Fatal("expected error on bad startup ACK")
	}
	if _, err := os.Stat(filepath.Join(dir, defenseBundleFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bad startup ACK bundle must be removed, err=%v", err)
	}
	e.mu.Lock()
	procAfter := state.process
	appliedAfter := state.defenseAppliedSeq
	e.mu.Unlock()
	if procAfter != nil || appliedAfter != 0 {
		t.Fatalf("half-baked child must be stopped on bad startup ACK: proc=%v applied=%d", procAfter, appliedAfter)
	}
}

func TestDefenseTrailingUsersReloadTimeoutRestartsChild(t *testing.T) {
	dir := t.TempDir()
	wrapper := makeDefenseHelperWrapper(t, dir)
	e := NewEngine(Options{BinPath: wrapper, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	state := &inboundState{
		tag:                 "node-a",
		dir:                 dir,
		spec:                &TranslatedInbound{UsersProto: UsersProtoMieru, Network: "tcp", ListenIP: "127.0.0.1", Port: 0},
		users:               map[string]core.User{},
		byID:                map[int64]core.User{},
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
	readFileInt := func(name string) int {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg1 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: 5 * time.Minute, ID: 1}},
	})
	_ = os.WriteFile(filepath.Join(dir, "emit_users_reload"), []byte("1"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "users_reload_delay_ms"), []byte("700"), 0600)
	startsBefore := readFileInt("starts")
	if _, err := e.ApplyPanelRules("p", pkg1); err == nil || !strings.Contains(err.Error(), "trailing users_reload") {
		t.Fatalf("expected trailing users_reload timeout error, got %v", err)
	}
	waitDefenseHelperStarts(t, dir, startsBefore+1)
	if len(state.reloadNotify) != 0 {
		t.Fatalf("stale users_reload leaked into reloadNotify: %d", len(state.reloadNotify))
	}

	// 下一次失败的 AddUsers 绝不能被旧进程的迟到 users_reload ok=1 误确认。
	_ = os.WriteFile(filepath.Join(dir, "fail_users_reload"), []byte("1"), 0600)
	time.Sleep(250 * time.Millisecond)
	if err := e.AddUsers("node-a", []core.User{{ID: 1, UUID: "user-one"}}); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("expected AddUsers rejected cleanly, got %v", err)
	}
}

func TestDefenseDualInboundRollbackZeroBaselineOnStartupACKFailure(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	wrap := makeDefenseHelperWrapper(t, t.TempDir())
	e := NewEngine(Options{BinPath: wrap, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	makeState := func(tag, dir string) *inboundState {
		return &inboundState{
			tag: tag, dir: dir,
			spec:                &TranslatedInbound{UsersProto: UsersProtoMieru, Network: "tcp", ListenIP: "127.0.0.1", Port: 0},
			usersRaw:            []byte(""),
			epoch:               1,
			workerDecision:      WorkerDecision{Effective: 1},
			reloadNotify:        make(chan reloadResult, 16),
			defenseReloadNotify: make(chan defenseReloadResult, 16),
		}
	}
	stateA := makeState("node-a", dirA)
	stateB := makeState("node-b", dirB)
	e.mu.Lock()
	e.inbounds["node-a"] = stateA
	e.inbounds["node-b"] = stateB
	e.mu.Unlock()
	if err := e.startInbound(stateA, filepath.Join(dirA, "users.tab")); err != nil {
		t.Fatal(err)
	}
	if err := e.startInbound(stateB, filepath.Join(dirB, "users.tab")); err != nil {
		t.Fatal(err)
	}
	waitDefenseHelperStarts(t, dirA, 1)
	waitDefenseHelperStarts(t, dirB, 1)
	_ = os.WriteFile(filepath.Join(dirA, "emit_users_reload"), []byte("1"), 0600)
	_ = os.WriteFile(filepath.Join(dirB, "emit_users_reload"), []byte("1"), 0600)

	readInt := func(dir, name string) int {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	pkg1 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: 5 * time.Minute, ID: 1}},
	})
	if _, err := e.ApplyPanelRules("p", pkg1); err != nil {
		t.Fatalf("pkg1 failed: %v", err)
	}

	// 入站 A 将先切到 seq=2，随后入站 B 返回 breaker_tripped；回滚重启 A 时注入启动 ACK 失败。
	_ = os.WriteFile(filepath.Join(dirA, "startup_bad_seq"), []byte("1"), 0600)
	_ = os.WriteFile(filepath.Join(dirB, "mode"), []byte("breaker"), 0600)
	pkg2 := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 2, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("203.0.113.0/24"), TTL: 5 * time.Minute, ID: 2}},
	})
	if _, err := e.ApplyPanelRules("p", pkg2); err == nil || !strings.Contains(err.Error(), "breaker_tripped") {
		t.Fatalf("expected breaker_tripped, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirA, defenseBundleFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected A bundle removed after zero-baseline fallback, err=%v", err)
	}
	waitDefenseHelperStarts(t, dirA, 3)
	waitDefenseHelperStarts(t, dirB, 2)
	if readInt(dirA, "cur_seq") != 0 || !stateA.process.alive() || stateA.defenseAppliedSeq != 0 {
		t.Fatalf("A not cleanly at zero baseline: cur_seq=%d alive=%v applied=%d", readInt(dirA, "cur_seq"), stateA.process.alive(), stateA.defenseAppliedSeq)
	}
	if argsA, _ := os.ReadFile(filepath.Join(dirA, "last_args")); strings.Contains(string(argsA), "--defense-bundle") || strings.Contains(string(argsA), "--defense-pin-pubkey") || !strings.Contains(string(argsA), "--defense-telemetry") {
		t.Fatalf("unexpected zero-baseline args for A: %s", string(argsA))
	}
	if readInt(dirB, "cur_seq") != 1 || !stateB.process.alive() || stateB.defenseAppliedSeq != 1 {
		t.Fatalf("B not cleanly rolled back to seq=1: cur_seq=%d alive=%v applied=%d", readInt(dirB, "cur_seq"), stateB.process.alive(), stateB.defenseAppliedSeq)
	}
}

func TestDefenseChainMinExpiryDoesNotResurrectExpiredSnapshotRule(t *testing.T) {
	dir := t.TempDir()
	wrapper := makeDefenseHelperWrapper(t, dir)
	e := NewEngine(Options{BinPath: wrapper, StateDir: t.TempDir(), ProbeABI: false, ProbeABISet: true})
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer e.Close()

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

	pub, priv, keyID := newTestRuleSigner(t)
	now := time.Now().UTC().Truncate(time.Second)
	snap := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Snapshot, Seq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: time.Minute, ID: 1}},
	})
	if _, err := e.ApplyPanelRules("p", snap); err != nil {
		t.Fatal(err)
	}
	dm := e.defenseMgr()
	dm.mu.Lock()
	expAfterSnap := dm.getOrCreateLocked("p").chainMinExpiry
	dm.mu.Unlock()

	deltaAdd := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Delta, Seq: 2, BaseSeq: 1, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Deny, Level: defrules.LevelTemp, Prefix: netip.MustParsePrefix("203.0.113.0/24"), TTL: 30 * time.Minute, ID: 2}},
	})
	if _, err := e.ApplyPanelRules("p", deltaAdd); err != nil {
		t.Fatal(err)
	}
	deltaRm := signTestBundle(t, pub, priv, keyID, defrules.Bundle{
		Kind: defrules.Delta, Seq: 3, BaseSeq: 2, Issued: now,
		Rules: []defrules.Rule{{Op: defrules.Remove, ID: 1}},
	})
	if _, err := e.ApplyPanelRules("p", deltaRm); err != nil {
		t.Fatal(err)
	}
	dm.mu.Lock()
	expAfterDeltas := dm.getOrCreateLocked("p").chainMinExpiry
	dm.mu.Unlock()
	if !expAfterDeltas.Equal(expAfterSnap) {
		t.Fatalf("chainMinExpiry advanced on delta add/remove: snap=%v after=%v", expAfterSnap, expAfterDeltas)
	}

	// 自然等到链内短 TTL 规则 A 过期后重启子进程，绝不得重放旧快照复活 A。
	dm.mu.Lock()
	dm.getOrCreateLocked("p").chainMinExpiry = time.Now().Add(80 * time.Millisecond)
	dm.mu.Unlock()
	time.Sleep(120 * time.Millisecond)
	e.applyMu.Lock()
	state.reloadMu.Lock()
	restartErr := e.restartInboundProcessLocked(state)
	state.reloadMu.Unlock()
	e.applyMu.Unlock()
	if restartErr != nil {
		t.Fatalf("restart failed: %v", restartErr)
	}
	if _, err := os.Stat(filepath.Join(dir, defenseBundleFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired snapshot chain must not be replayed, err=%v", err)
	}
	waitDefenseHelperStarts(t, dir, 2)
	if b, _ := os.ReadFile(filepath.Join(dir, "cur_seq")); strings.TrimSpace(string(b)) != "0" || state.defenseAppliedSeq != 0 {
		t.Fatalf("expected child at seq=0 after expired chain restart, cur_seq=%q applied=%d", strings.TrimSpace(string(b)), state.defenseAppliedSeq)
	}
}

func TestDrainDefenseWindowScopedCoreAndMonotonicRestart(t *testing.T) {
	e := NewEngine(Options{StateDir: t.TempDir()})
	prefixA := core.TagScopePrefix("panel-a-id")
	prefixB := core.TagScopePrefix("panel-b-id")
	scopedA := core.NewScopedCore(e, prefixA)
	scopedB := core.NewScopedCore(e, prefixB)

	stateA := &inboundState{tag: prefixA + "node-1", epoch: 1, workerDecision: WorkerDecision{Effective: 2}}
	stateB := &inboundState{tag: prefixB + "node-1", epoch: 1, workerDecision: WorkerDecision{Effective: 1}}
	e.inbounds[stateA.tag] = stateA
	e.inbounds[stateB.tag] = stateB

	now := time.Unix(1_700_000_000, 0)
	if w := scopedA.DrainDefenseWindow("panel-a-id", now); len(w.Buckets) != 0 {
		t.Fatalf("expected empty initial window A: %#v", w)
	}
	if w := scopedB.DrainDefenseWindow("panel-b-id", now); len(w.Buckets) != 0 {
		t.Fatalf("expected empty initial window B: %#v", w)
	}

	e.commitDefense(stateA.tag, 1, defenseSnapshot{
		Epoch: 1, Seq: 1, SourceID: "w:0", RuleDrops: 3, WouldGrey: 2,
		Rows: []defenseBucketRow{{Source: "198.51.100.7", Scenario: 1, Detail: 4, Count: 5, FirstMS: now.UnixMilli(), LastMS: now.UnixMilli(), Inbound: "vless-reality"}},
	})
	e.commitDefense(stateA.tag, 1, defenseSnapshot{
		Epoch: 1, Seq: 1, SourceID: "w:1", RuleDrops: 4, WouldGrey: 1,
		Rows: []defenseBucketRow{{Source: "198.51.100.7", Scenario: 1, Detail: 4, Count: 6, FirstMS: now.UnixMilli(), LastMS: now.Add(time.Second).UnixMilli(), Inbound: "vless-reality"}},
	})
	e.commitDefense(stateB.tag, 1, defenseSnapshot{
		Epoch: 1, Seq: 1, SourceID: "w:0", RuleDrops: 9,
		Rows: []defenseBucketRow{{Source: "203.0.113.8", Scenario: 7, Detail: 2, Count: 2, FirstMS: now.UnixMilli(), LastMS: now.UnixMilli(), Inbound: "vless-reality"}},
	})

	wa := scopedA.DrainDefenseWindow("panel-a-id", now.Add(5*time.Second))
	if len(wa.Buckets) != 1 || wa.Buckets[0].Inbound != "node-1" || wa.Buckets[0].Count != 11 || wa.Buckets[0].Detail != 4 {
		t.Fatalf("wa buckets=%#v", wa.Buckets)
	}
	if wa.Stats.RuleDrops != 7 || wa.Stats.WouldGrey != 3 {
		t.Fatalf("wa stats=%#v", wa.Stats)
	}
	wb := scopedB.DrainDefenseWindow("panel-b-id", now.Add(5*time.Second))
	if len(wb.Buckets) != 1 || wb.Buckets[0].Inbound != "node-1" || wb.Buckets[0].Source != "203.0.113.8" || wb.Stats.RuleDrops != 9 {
		t.Fatalf("wb=%#v", wb)
	}

	foldDefenseStatsOffset(stateA)
	stateA.epoch = 2
	e.commitDefense(stateA.tag, 2, defenseSnapshot{Epoch: 2, Seq: 1, SourceID: "w:0", RuleDrops: 2})
	wa2 := scopedA.DrainDefenseWindow("panel-a-id", now.Add(10*time.Second))
	if wa2.Stats.RuleDrops != 9 || wa2.Stats.WouldGrey != 3 {
		t.Fatalf("stats regressed across restart: %#v", wa2.Stats)
	}
}
