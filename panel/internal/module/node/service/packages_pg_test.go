package service

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleet "github.com/aegispanel/aegis/internal/module/fleet/service"
)

func TestPinnedPackagesAndWithdrawal(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	dir := t.TempDir()
	restart := func() { e.fleet.UsePdndDist(dir, "https://panel.example.test") }
	restart()
	install := func(v string) {
		amd, arm := []byte(v+"-amd"), []byte(v+"-arm")
		raw := strings.Replace(string(twoArchManifest(amd, arm)), "v2026.10.21", v, 1)
		writeDist(t, dir, map[string][]byte{fleet.PdndArtifactAMD64: amd, fleet.PdndArtifactARM64: arm, fleet.PdndManifestFile: []byte(raw), fleet.PdndSignatureFile: validSig()})
	}
	send := func(v string) (uuid.UUID, string) {
		install(v)
		a := e.readyServer(t, ctx, "package-"+v)
		requestOneUpgrade(t, e, ctx, sess, a.ID)
		cmds := sess.commands()
		cmd := cmds[len(cmds)-1].cmd
		_, q, _ := strings.Cut(cmd.BinaryURL, "?")
		if q != "manifest="+distSum(cmd.Manifest) {
			t.Fatal(cmd.BinaryURL)
		}
		return a.ID, q
	}
	b, qb := send("B")
	_, qc := send("C")
	restart()
	check := func(q, v string) {
		t.Helper()
		for name, suffix := range map[string]string{fleet.PdndArtifactAMD64: "-amd", fleet.PdndArtifactARM64: "-arm"} {
			a, err := e.fleet.OpenPdndDownload(ctx, name, q)
			if v == "" {
				if err == nil {
					a.File.Close()
					t.Fatal("已撤回仍可下载", q)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(a.File)
			a.File.Close()
			if err != nil || string(data) != v+suffix {
				t.Fatalf("%s: %s %v", q, data, err)
			}
		}
	}
	check(qb, "B")
	check(qc, "C")
	inFlight, err := e.fleet.OpenPdndDownload(ctx, fleet.PdndArtifactAMD64, qb)
	if err != nil {
		t.Fatal(err)
	}
	defer inFlight.File.Close()
	if err := e.fleet.WithdrawPdnd(ctx, "unknown"); err == nil {
		t.Fatal("允许撤回未知版本")
	}
	for range 2 {
		if err := e.fleet.WithdrawPdnd(ctx, "B"); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	check(qb, "")
	check(qc, "C")
	check("", "C")
	if data, err := io.ReadAll(inFlight.File); err != nil || string(data) != "B-amd" {
		t.Fatal("在途下载中断")
	}
	if upgradeOpenCount(t, e, ctx, b) != 1 {
		t.Fatal("撤回不应提前结束任务")
	}
	if err := e.svc.RecordHello(ctx, b, Hello{BinarySHA256: distSum([]byte("B-amd"))}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := e.row(ctx, `SELECT status FROM server_instance_upgrades WHERE id = ?`, upgradeJobID(t, e, ctx, b)).Scan(&st); err != nil || st != fleet.UpgradeSucceeded {
		t.Fatal(st, err)
	}
	install("B")
	check("", "")
	if _, err := e.fleet.PdndChecksum(ctx, fleet.PdndArtifactAMD64); err == nil {
		t.Fatal("撤回仍提供安装摘要")
	}
	if _, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{b}, nil); err == nil || len(sess.commands()) != 2 {
		t.Fatal("撤回仍可发起任务")
	}
}
