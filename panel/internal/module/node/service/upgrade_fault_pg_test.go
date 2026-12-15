package service

import (
	"bytes"
	"testing"
	"time"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// 成功信号是重连 Hello 的实际摘要，没有任务号。B 超时后 C 已下发，不能只按机器认成功。
func TestUpgradeLateHelloKeepsNewTarget(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	id := e.readyServer(t, ctx, "late-target").ID
	b := upgradeDist(t, e.fleet)
	requestOneUpgrade(t, e, ctx, sess, id)
	first := upgradeJobID(t, e, ctx, id)
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET created_at = now() - interval '2 hour', deadline_at = now() - interval '1 hour' WHERE id = ?`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.WatchUpgrades(ctx); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	amd, arm := []byte("C-amd64"), []byte("C-arm64")
	manifest := bytes.Replace(twoArchManifest(amd, arm), []byte("v2026.10.21"), []byte("v2026.10.22"), 1)
	writeDist(t, dir, map[string][]byte{
		fleetsvc.PdndArtifactAMD64: amd, fleetsvc.PdndArtifactARM64: arm,
		fleetsvc.PdndManifestFile:  bytes.Replace(manifest, []byte("1792540800"), []byte("1792627200"), 1),
		fleetsvc.PdndSignatureFile: validSig(),
	})
	e.fleet.UsePdndDist(dir, "https://panel.example.test")
	requestOneUpgrade(t, e, ctx, sess, id)
	second := upgradeJobID(t, e, ctx, id)
	c := distSum(amd)
	check := func(want string) {
		t.Helper()
		var old, current, target, version string
		if err := e.row(ctx, `SELECT b.status,c.status,c.target_sha256,c.target_version FROM server_instance_upgrades b, server_instance_upgrades c WHERE b.id=? AND c.id=?`, first, second).Scan(&old, &current, &target, &version); err != nil {
			t.Fatal(err)
		}
		if old != fleetsvc.UpgradeTimedOut || current != want || target != c || version != "v2026.10.22" || upgradeJobID(t, e, ctx, id) != second {
			t.Fatalf("B=%s C=%s (%s %s)，应为超时和 %s", old, current, version, target, want)
		}
	}
	check(fleetsvc.UpgradeSent)
	for i, sha := range []string{b, c, b} {
		if err := e.svc.RecordHello(ctx, id, Hello{BinarySHA256: sha}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			check(fleetsvc.UpgradeSent)
		} else {
			check(fleetsvc.UpgradeSucceeded)
		}
	}
}
