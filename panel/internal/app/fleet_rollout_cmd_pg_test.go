package app

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 节点端收敛的真实路径：真引擎跑在真套接字上，pandora fleet rollout 经它读写，只看命令的输出与库里的事实。
// 钉住：种下的缺省（observe、跟随、没有目标）；写错的模式被拒、on 与 observe 能来回切；指定目标、暂不升名单真落库并留记成系统的审计。
func TestOpsSocketRolloutPath(t *testing.T) {
	dist := filepath.Join(t.TempDir(), "pdnd-dist")
	if err := os.Mkdir(dist, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANDORA_PDND_DIST_DIR", dist)
	const artifact = "pandora-native-linux-amd64"
	binary := []byte("rollout path binary")
	manifest := fmt.Sprintf(`{"schema":1,"version":"v2026.12.9","serial":900,"artifacts":{"linux-amd64":{"file":"%s","sha256":"%x"}}}`, artifact, sha256.Sum256(binary))
	sig := `{"key_id":"0123456789abcdef","sig":"` + base64.StdEncoding.EncodeToString(make([]byte, 64)) + `"}`
	for name, data := range map[string][]byte{artifact: binary, "pdnd-manifest.json": []byte(manifest), "pdnd-manifest.json.sig": []byte(sig)} {
		if err := os.WriteFile(filepath.Join(dist, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	s := newStack(t)
	sock := serveOnSocket(t, s.ops)
	// 设置是单行表、用例之间共用一个库：先摆回缺省，结束时再摆回去
	reset := func() {
		s.exec(`UPDATE fleet_rollout SET mode = 'observe', follow = true, target_manifest_sha = NULL, target_version = NULL,
			target_serial = NULL, target_since = NULL, pilots = '{}'`)
		s.exec(`DELETE FROM fleet_rollout_excluded`)
	}
	reset()
	t.Cleanup(reset)
	srvID := uuid.Must(uuid.NewV7())
	name := "rollout-srv-" + randHex(12)
	s.exec(`INSERT INTO servers (id, name, hostname, status) VALUES (?, ?, 'rollout.test', 'ready')`, srvID, name)
	s.exec(`INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, srvID, srvID)

	porcelain := func() map[string]string {
		t.Helper()
		out, err := runFleet(t, "rollout", "--socket", sock, "--porcelain")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		var keys []string
		for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				t.Fatalf("--porcelain 的行不是 KEY=VALUE：%q", line)
			}
			got[k] = v
			keys = append(keys, k)
		}
		if want := "MODE FOLLOW TARGET_VERSION TARGET_SERIAL STATE REASON TOTAL ON_TARGET OPEN WAITING ATTENTION"; strings.Join(keys, " ") != want {
			t.Fatalf("--porcelain 的键不对：%v", keys)
		}
		return got
	}
	audits := func() int64 {
		return s.count(`SELECT count(*) FROM audit_events WHERE action = 'server.rollout_changed'
			AND actor_kind = 'system' AND actor_id IS NULL AND ip_hash IS NULL AND ip_enc IS NULL`)
	}

	if p := porcelain(); p["MODE"] != "observe" || p["FOLLOW"] != "true" || p["TARGET_VERSION"] != "" || p["STATE"] != "idle" || p["REASON"] != "no_target" {
		t.Fatalf("缺省应是 observe、跟随、没有目标：%v", p)
	}

	// 写错的模式被面板拒掉，库里不变
	base := audits()
	if _, err := runFleet(t, "rollout", "set", "--socket", sock, "--mode", "auto"); err == nil || exitCode(err) != 1 ||
		!strings.Contains(err.Error(), "422") || !strings.Contains(err.Error(), "只能是 off、observe 或 on") {
		t.Fatalf("写错的模式应被拒：%v", err)
	}
	if p := porcelain(); p["MODE"] != "observe" || audits() != base {
		t.Fatalf("被拒的修改不该落库、不留审计：%v", p)
	}
	// 打开下发再拨回只判定：都落库、各留一条审计（没有目标，什么都不会发）
	if out, err := runFleet(t, "rollout", "set", "--socket", sock, "--mode", "on"); err != nil || !strings.HasPrefix(out, "mode\ton\tfollow\ttrue\n") {
		t.Fatalf("mode=on 应生效：%q %v", out, err)
	}
	if _, err := runFleet(t, "rollout", "set", "--socket", sock, "--mode", "observe"); err != nil {
		t.Fatal(err)
	}
	if p := porcelain(); p["MODE"] != "observe" || audits() != base+2 {
		t.Fatalf("on 与 observe 来回切应各留一条审计：%v，审计 %d → %d", p, base, audits())
	}
	base = audits()

	// 指定目标：面板现在托管的包。服务器没连着，判成 skip / not_connected
	out, err := runFleet(t, "rollout", "set", "--socket", sock, "--follow=false", "--target", "current")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "mode\tobserve\tfollow\tfalse\ntarget\tv2026.12.9\t900\t") ||
		!strings.Contains(out, "\n"+name+"\tskip\tnot_connected\t-\t"+srvID.String()+"\t"+srvID.String()+"\n") {
		t.Fatalf("set 之后的现状不对：%q", out)
	}
	if p := porcelain(); p["FOLLOW"] != "false" || p["TARGET_VERSION"] != "v2026.12.9" || p["TARGET_SERIAL"] != "900" || p["STATE"] != "done" || p["TOTAL"] != "1" {
		t.Fatalf("指定目标后的摘要不对：%v", p)
	}
	if got := s.count(`SELECT count(*) FROM fleet_rollout WHERE target_manifest_sha = ? AND NOT follow`, fmt.Sprintf("%x", sha256.Sum256([]byte(manifest)))); got != 1 || audits() != base+1 {
		t.Fatalf("目标应落库（清单摘要）并留一条记成系统的审计：行 %d，审计 %d → %d", got, base, audits())
	}

	// 暂不升名单：加入、现状里看得见、移出
	if out, err = runFleet(t, "rollout", "exclude", "--socket", sock, srvID.String(), "--why", "线路在修"); err != nil || out != srvID.String()+"\t线路在修\n" {
		t.Fatalf("exclude：%q %v", out, err)
	}
	if out, err = runFleet(t, "rollout", "--socket", sock); err != nil || !strings.Contains(out, "\n"+name+"\tskip\texcluded\t") {
		t.Fatalf("名单里的服务器应显示 excluded：%q %v", out, err)
	}
	if p := porcelain(); p["TOTAL"] != "0" {
		t.Fatalf("名单里的服务器不计入 TOTAL：%v", p)
	}
	if _, err = runFleet(t, "rollout", "exclude", "--socket", sock, uuid.NewString(), "--why", "x"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("不存在的服务器应回 404：%v", err)
	}
	if out, err = runFleet(t, "rollout", "include", "--socket", sock, srvID.String()); err != nil || out != srvID.String()+"\n" {
		t.Fatalf("include：%q %v", out, err)
	}
	if got := s.count(`SELECT count(*) FROM fleet_rollout_excluded`); got != 0 || audits() != base+3 {
		t.Fatalf("移出后名单应为空，加入与移出各留一条审计：名单 %d 行，审计 %d → %d", got, base, audits())
	}
}
