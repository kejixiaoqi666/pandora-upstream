package fwhelper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperRejectsSymlinkAndFIFORulesAndDirSymlinkDeepHunt(t *testing.T) {
	// 1) Symlink rules.json pointing to a secret file outside defense dir must be rejected
	// without reading the target or leaking target contents into status.json.
	t.Run("RejectSymlinkRulesFile", func(t *testing.T) {
		e := newEnv(t)
		secretDir := t.TempDir()
		secretFile := filepath.Join(secretDir, "root-secret")
		const secretMarker = "SUPER_SECRET_TOKEN_XYZ_991"
		if err := os.WriteFile(secretFile, []byte(secretMarker), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secretFile, e.h.RulesFile); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := e.h.Run(context.Background()); err != nil {
			t.Fatalf("Run returned unexpected error: %v", err)
		}
		st := e.status(t)
		if st.OK || st.Applied {
			t.Fatalf("symlink rules.json should be rejected: %+v", st)
		}
		if strings.Contains(st.Error, secretMarker) || strings.Contains(st.Error, "invalid character 'S'") {
			t.Fatalf("helper followed symlink and parsed secret file: %q", st.Error)
		}
	})

	// 2) FIFO at rules.json must fail immediately instead of hanging root helper.
	t.Run("RejectFIFORulesFileWithoutBlocking", func(t *testing.T) {
		e := newEnv(t)
		if err := syscall.Mkfifo(e.h.RulesFile, 0o600); err != nil {
			t.Skipf("mkfifo unavailable: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			done <- e.h.Run(context.Background())
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run error: %v", err)
			}
			st := e.status(t)
			if st.OK || st.Applied {
				t.Fatalf("FIFO rules.json should be rejected: %+v", st)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("fwhelper.Run hung opening FIFO at rules.json")
		}
	})

	// 3) Symlinked defense directory must not allow writeFileAtomic to write outside.
	t.Run("RejectSymlinkedDefenseDirectory", func(t *testing.T) {
		e := newEnv(t)
		outside := t.TempDir()
		defDir := filepath.Dir(e.h.StatusFile)
		if err := os.RemoveAll(defDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, defDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := writeFileAtomic(e.h.StatusFile, []byte(`{"ok":true}`), 0o644); err == nil {
			t.Fatalf("writeFileAtomic followed symlinked parent directory %s -> %s", defDir, outside)
		}
		if _, err := os.Stat(filepath.Join(outside, filepath.Base(e.h.StatusFile))); err == nil {
			t.Fatalf("status.json was written into symlink target %s", outside)
		}
	})
}

func TestNftRuleInjectionRejectedDeepHunt(t *testing.T) {
	injections := []string{
		"198.51.100.1/32; flush ruleset",
		"198.51.100.1/32\nadd rule inet pandora_defense in accept",
		"198.51.100.1/32 } delete table inet pandora_defense #",
		`"198.51.100.1/32"`,
		"198.51.100.1/32 timeout 1s",
		"::ffff:127.0.0.1/128",
		"fe80::1%eth0/128",
		"0.0.0.0/0",
		"::/0",
		"10.0.0.1/8", // non-zero host bits
	}
	for _, payload := range injections {
		r := baseRules()
		r.Deny = []Deny{{Prefix: payload, ExpiresUnix: exp(300)}}
		if _, err := r.Compile(testNow); err == nil {
			t.Errorf("deny accepted malicious prefix %q", payload)
		}
		// NeverBlock allows wide prefixes, but must still reject injection / 4in6 / host bits / zones.
		if payload != "0.0.0.0/0" && payload != "::/0" {
			r2 := baseRules()
			r2.NeverBlock = []string{payload}
			if _, err := r2.Compile(testNow); err == nil {
				t.Errorf("never_block accepted malicious prefix %q", payload)
			}
		}
	}
}
