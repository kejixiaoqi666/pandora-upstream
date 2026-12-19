package upgrade

import (
	"os"
	"testing"
	"time"
)

func TestPreflightReportsPreviousBinaryAndDrainIndependently(t *testing.T) {
	a, now := newRevertAgent(t)
	read := func() Preflight { return readPreflight(t, a) }
	a.Draining = func() bool { return true }
	if p := read(); p.Process != "draining" || p.Backup != "present" || p.PreviousSHA256 != sha256HexOf(helperOldBin) || p.RemainingSec != 47*3600 {
		t.Fatal(p)
	}
	a.Draining = func() bool { return false }
	writeAgentPrev(t, a, helperOldBin, now.Add(-49*time.Hour))
	if p := read(); p.Process != "clear" || p.Backup != "present" || p.RemainingSec != 0 {
		t.Fatal(p)
	}
	writeAgentPrev(t, a, helperNewBin, now)
	if p := read(); p.Backup != "invalid" || p.PreviousSHA256 != "" {
		t.Fatal(p)
	}
	path := a.binPath() + ".prev"
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if p := read(); p.Backup != "missing" {
		t.Fatal(p)
	}
	if err := os.Symlink(a.binPath(), path); err != nil {
		t.Fatal(err)
	}
	if p := read(); p.Backup != "invalid" {
		t.Fatal(p)
	}
}

// readPreflight 等后台算完 .prev 的摘要再返回自检结果。
func readPreflight(t *testing.T, a *Agent) Preflight {
	t.Helper()
	for deadline := time.Now().Add(time.Second); ; {
		p := a.Preflight()
		if p.Backup != "checking" {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatal("读取副本超时")
		}
		time.Sleep(time.Millisecond)
	}
}
