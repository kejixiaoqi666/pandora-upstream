package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// connBudgetMargin 是两个服务的连接池之外，留给同时连库的别的客户端的条数（都以 pandora_owner 或 postgres 连、
// 不吃超级用户预留，所以要从普通连接里留）：
//   - pandora migrate status / verify（服务照常跑着时运维也会跑）1 条；
//   - 每天的备份 pg_dump 1 条，巡检 / 校验备份的 pg_restore --list 与 psql 1～2 条；
//   - 运维手工 psql、pandora admin 子命令 2～3 条（子命令的池上限也是 database.max_conns，但只按需建连接）；
//   - 只读的外部读取进程（如面板机上可选的统计读取）约 2 条；
//   - 再留 2 条余量给连接回收的空档（池关掉旧连接与 PG 回收后端进程之间有一个短暂的重叠）。
//
// 合计约 10。池的上限是上界、平时只用到一部分（生产实测两个服务合计 12～15 条），这里按上界算，宁紧不松。
const connBudgetMargin = 10

// serve 的池（database.max_conns 缺省）+ worker 的池（单元里的 PANDORA_DATABASE_MAX_CONNS）+ 余量，
// 不能超过 postgresql-pandora.conf 的 max_connections 减去超级用户与 pg_use_reserved_connections 的预留：
// 超了，两个服务池都打满时迁移、备份、psql 就会报 too many clients。改其中任何一处（缺省池、worker 单元、PG 调参）都要过这条。
func TestDBConnectionBudgetFitsPostgresConfig(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	serve := cfg.Database.MaxConns
	deploy := filepath.Join("..", "..", "..", "deploy")
	if v, ok := unitEnv(t, filepath.Join(deploy, "systemd", "pandora-serve.service"), "PANDORA_DATABASE_MAX_CONNS"); ok {
		serve = v
	}
	worker, ok := unitEnv(t, filepath.Join(deploy, "systemd", "pandora-worker.service"), "PANDORA_DATABASE_MAX_CONNS")
	if !ok {
		// worker 单元不设就用缺省，与 serve 一样大
		worker = cfg.Database.MaxConns
	}
	pg := pgConf(t, filepath.Join(deploy, "postgresql-pandora.conf"))
	maxConns, ok := pg["max_connections"]
	if !ok {
		t.Fatal("postgresql-pandora.conf 没写 max_connections：连接预算没法核")
	}
	// 没写的取 PostgreSQL 18 的缺省：superuser_reserved_connections 3，reserved_connections 0
	reserved := 3
	if v, ok := pg["superuser_reserved_connections"]; ok {
		reserved = v
	}
	reserved += pg["reserved_connections"]
	if need, have := serve+worker+connBudgetMargin, maxConns-reserved; need > have {
		t.Fatalf("连接预算超了：serve %d + worker %d + 余量 %d = %d，PostgreSQL 普通连接只有 max_connections %d − 预留 %d = %d",
			serve, worker, connBudgetMargin, need, maxConns, reserved, have)
	}
}

// unitEnv 读 systemd 单元里 Environment=KEY=整数 的值（后出现的胜，同 systemd）。
func unitEnv(t *testing.T, path, key string) (int, bool) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	val, found := 0, false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		rest, ok := strings.CutPrefix(line, "Environment=")
		if !ok {
			continue
		}
		for _, kv := range strings.Fields(strings.Trim(rest, `"`)) {
			k, v, _ := strings.Cut(kv, "=")
			if k != key {
				continue
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("%s：%s 不是整数：%q", path, key, v)
			}
			val, found = n, true
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return val, found
}

// pgConf 读 postgresql.conf 风格文件里值为整数的 name = value 行（去掉行尾注释）。
func pgConf(t *testing.T, path string) map[string]int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(v), "'")); err == nil {
			out[strings.TrimSpace(k)] = n
		}
	}
	return out
}
