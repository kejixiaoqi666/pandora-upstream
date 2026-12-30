package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
)

func TestOpsWithdrawBlocksPublicDownloads(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PANDORA_PDND_DIST_DIR", dir)
	const name = "pandora-native-linux-amd64"
	data := []byte("version B")
	raw := fmt.Sprintf(`{"schema":1,"version":"B","serial":2,"artifacts":{"linux-amd64":{"file":"%s","sha256":"%x"}}}`, name, sha256.Sum256(data))
	query := fmt.Sprintf("?manifest=%x", sha256.Sum256([]byte(raw)))
	archive := dir + "-versions/" + strings.TrimPrefix(query, "?manifest=")
	if err := os.MkdirAll(archive, 0700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, archive} {
		for file, b := range map[string][]byte{name: data, "pdnd-manifest.json": []byte(raw)} {
			if err := os.WriteFile(d+"/"+file, b, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	s := newStack(t)
	sock := serveOnSocket(t, s.ops)
	check := func(want int) {
		t.Helper()
		for _, path := range []string{"/pdnd/bin/" + name, "/pdnd/bin/" + name + query, "/pdnd/sha256/" + name} {
			if st, body := s.api(s.pub, "", http.MethodGet, path, ""); st != want {
				t.Fatalf("%s: %d %s", path, st, body)
			}
		}
	}
	check(200)
	if out, err := runFleet(t, "withdraw", "--socket", sock, "B"); err != nil || strings.TrimSpace(out) != "B" {
		t.Fatal(out, err)
	}
	check(404)
}

// 本机运维套接字的真实路径：真引擎跑在真套接字上，pandora fleet 经它读写，只看命令的输出与库里的事实。
// 这个入口不登录，所以这里钉三件事：不带任何凭据就能用；用了审计记成系统（带伪造的来源头也一样）；
// 套接字上到不了后台的其他接口，后台进了只读模式它的写也被拒。
func TestOpsSocketFleetPath(t *testing.T) {
	// 退回要锁安装目录，但不需要发布包；不依赖测试机装过面板。
	t.Setenv("PANDORA_PDND_DIST_DIR", t.TempDir()+"/pdnd-dist")
	s := newStack(t)
	sock := serveOnSocket(t, s.ops)
	srvID := uuid.Must(uuid.NewV7())
	name := "ops-srv-" + randHex(12)
	s.exec(`INSERT INTO servers (id, name, hostname, status) VALUES (?, ?, 'ops.test', 'ready')`, srvID, name)

	// 服务器列表：没连着的服务器看得见，不能升
	out, err := runFleet(t, "servers", "--socket", sock)
	if err != nil {
		t.Fatal(err)
	}
	var row []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Split(line, "\t"); f[0] == srvID.String() {
			row = f
		}
	}
	if len(row) != 12 || row[1] != name || row[2] != "offline" || row[6] == "available" || row[6] == "-" {
		t.Fatalf("服务器那一行不对：%q（全部输出 %q）", row, out)
	}

	// 经通道退回：没有机器连着，退不了，但「试过」要留审计，记成系统、没有发起人、没有来源地址
	revertAudits := func(extra string) int64 {
		return s.count(`SELECT count(*) FROM audit_events WHERE action = 'server.revert_requested'` + extra)
	}
	const asSystem = ` AND actor_kind = 'system' AND actor_id IS NULL AND ip_hash IS NULL AND ip_enc IS NULL`
	all, system := revertAudits(""), revertAudits(asSystem)
	out, err = runFleet(t, "revert", "--socket", sock, srvID.String())
	if err != nil {
		t.Fatal(err)
	}
	if f := strings.Split(strings.TrimSpace(out), "\t"); len(f) != 3 || f[0] != srvID.String() || f[1] == "sent" || f[1] == "-" || f[2] != "-" {
		t.Fatalf("退回的结果不对：%q", out)
	}
	if a, sy := revertAudits(""), revertAudits(asSystem); a != all+1 || sy != system+1 {
		t.Fatalf("退回应留一条记成系统的审计：全部 %d → %d，系统 %d → %d", all, a, system, sy)
	}

	// 带着伪造的来源头与一个乱写的令牌直接发：照样受理，审计仍是系统（不是「某个 IP 的匿名访客」，也不因为令牌无效被拒）
	client := newFleetClient(sock).http
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://pandora/v1/servers/revert",
		strings.NewReader(`{"server_ids":["`+srvID.String()+`"]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("带转发头的退回应受理，得 %d", resp.StatusCode)
	}
	if a, sy := revertAudits(""), revertAudits(asSystem); a != all+2 || sy != system+2 {
		t.Fatalf("带转发头的退回也应记成系统：全部 %d → %d，系统 %d → %d", all, a, system, sy)
	}

	// 升级：这条路由不登录也到得了业务层。测试装配里没有可用的节点端发布包，业务层回 409 或 503，不是 401 / 404
	if _, err := runFleet(t, "upgrade", "--socket", sock, srvID.String()); err != nil &&
		!strings.Contains(err.Error(), "面板拒绝（409") && !strings.Contains(err.Error(), "面板拒绝（503") {
		t.Fatalf("升级应到业务层：%v", err)
	}

	// 套接字上只有登记的那几条（TestOpsEngineRoutes）：后台别的接口（哪怕只读的）在这里不存在
	for _, p := range []string{"/v1/users", "/v1/audit", "/v1/servers/" + srvID.String(), "/healthz"} {
		if _, err := newFleetClient(sock).do(context.Background(), http.MethodGet, p, nil); err == nil || !strings.Contains(err.Error(), "404") {
			t.Errorf("GET %s 在本机运维套接字上应是 404：%v", p, err)
		}
	}

	// 后台只读模式：本机入口的写同样被拒（它能做的不比登录的管理员多），读照常
	ctx := context.Background()
	if err := s.svc.settings.SetSwitch(ctx, settingssvc.SwitchAdminWrites, false, "演练"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.svc.settings.SetSwitch(ctx, settingssvc.SwitchAdminWrites, true, ""); err != nil {
			t.Errorf("没把只读模式关回去：%v", err)
		}
	})
	if _, err := runFleet(t, "revert", "--socket", sock, srvID.String()); err == nil || !strings.Contains(err.Error(), "只读") {
		t.Fatalf("只读模式下退回应被拒：%v", err)
	}
	if a := revertAudits(""); a != all+2 {
		t.Fatalf("被只读门拒掉的退回不该到业务层：审计 %d 条，应 %d", a, all+2)
	}
	if _, err := runFleet(t, "servers", "--socket", sock); err != nil {
		t.Fatalf("只读模式下读应照常：%v", err)
	}
}
