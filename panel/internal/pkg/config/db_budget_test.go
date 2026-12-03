package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// connBudgetMargin 是两个服务的连接池之外，留给同时连库的别的客户端的条数，从普通连接里留。
// superuser_reserved_connections 是从 max_connections 里划出来、普通连接用满后只有超级用户还能用的几条：迁移以
// pandora_owner 连、不是超级用户，用不上它们；备份与手工 psql 以 postgres 超级用户连，用得上，但那几条要留作
// 「池全打满时超级用户还能连进来排查」的最后一道口子，所以这里把这些客户端也都算进普通连接：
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

// unitEnv 读 systemd 单元里 Environment= 给 key 设的整数值。
func unitEnv(t *testing.T, path, key string) (int, bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, found, err := unitEnvValue(string(b), key)
	if err != nil {
		t.Fatalf("%s：%v", path, err)
	}
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s：%s 不是整数：%q", path, key, v)
	}
	return n, true
}

// unitEnvValue 按 systemd 的规则取单元文本里 Environment= 给 key 设的值：一行可以有多个赋值，以空白分开；
// 单引号、双引号可以括住整个赋值或其中一段（括起来的空白不分词）；后出现的胜；空的 Environment= 清空前面设过的全部。
// 转义只认 \a \b \f \n \r \t \v \s \\ \" \'；行尾反斜杠续行、\x 一类的数字转义与别的转义单元里不用，遇到就报错。
func unitEnvValue(unit, key string) (string, bool, error) {
	val, found := "", false
	for _, line := range strings.Split(unit, "\n") {
		// systemd 认 `Environment = A=1`：键名与第一个 = 两边的空白都去掉
		name, rest, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(name) != "Environment" {
			continue
		}
		rest = strings.TrimSpace(rest)
		words, err := systemdWords(rest)
		if err != nil {
			return "", false, fmt.Errorf("%q：%w", line, err)
		}
		if len(words) == 0 {
			val, found = "", false
			continue
		}
		for _, kv := range words {
			if k, v, _ := strings.Cut(kv, "="); k == key {
				val, found = v, true
			}
		}
	}
	return val, found, nil
}

// systemdWords 照 systemd 的 extract_first_word（EXTRACT_UNQUOTE | EXTRACT_CUNESCAPE）把一行切成词。
func systemdWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord, escaped := false, false
	var quote rune
	for _, r := range s {
		switch {
		case escaped:
			// 只认 systemd cunescape_one 里不带数字的那几个；\x、\0..\7、\u、\U 与别的字符（含空白）不支持，
			// 明确报错，不悄悄吞掉反斜杠（吞掉会读成与 systemd 不同的值，预算就核错了）
			e, ok := map[rune]rune{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v', 's': ' ', '\\': '\\', '"': '"', '\'': '\''}[r]
			if !ok {
				return nil, fmt.Errorf("不支持的转义 \\%c", r)
			}
			cur.WriteRune(e)
			escaped = false
		case r == '\\':
			inWord, escaped = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inWord, quote = true, r
		case unicode.IsSpace(r):
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("引号没有配对或行尾是反斜杠")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

// 单元里的 Environment= 写法各式各样，取值要和 systemd 一致，否则预算核的是错的数（取不到就回落到缺省 30）。
func TestUnitEnvValue(t *testing.T) {
	const key = "PANDORA_DATABASE_MAX_CONNS"
	for _, c := range []struct {
		name, unit, want string
		found            bool
	}{
		{"单个赋值", `Environment=PANDORA_DATABASE_MAX_CONNS=10`, "10", true},
		{"整行一对引号", `Environment="PANDORA_DATABASE_MAX_CONNS=10"`, "10", true},
		{"一行多个带引号的赋值", `Environment="A=1" "PANDORA_DATABASE_MAX_CONNS=40"`, "40", true},
		{"一行多个不带引号的赋值", `Environment=A=1 PANDORA_DATABASE_MAX_CONNS=40 B=2`, "40", true},
		{"引号括住值的一段", `Environment=PANDORA_DATABASE_MAX_CONNS='4'"0" A="x y"`, "40", true},
		{"一对引号里的空白不分词", `Environment="A=1 PANDORA_DATABASE_MAX_CONNS=40"`, "", false},
		{"\\s 是空格、不分词", `Environment=A=x\sPANDORA_DATABASE_MAX_CONNS=40`, "", false},
		{"转义的引号不括词", `Environment=A=\"x PANDORA_DATABASE_MAX_CONNS=40`, "40", true},
		{"后出现的胜", "Environment=PANDORA_DATABASE_MAX_CONNS=10\nEnvironment=\"A=1\" \"PANDORA_DATABASE_MAX_CONNS=20\"", "20", true},
		{"空赋值清空前面的", "Environment=PANDORA_DATABASE_MAX_CONNS=10\nEnvironment=\nEnvironment=A=1", "", false},
		{"前缀相同的别的键不算", `Environment=PANDORA_DATABASE_MAX_CONNS_X=10`, "", false},
		{"键名与等号两边带空白", `Environment = PANDORA_DATABASE_MAX_CONNS=40`, "40", true},
		{"别的指令不算", `EnvironmentFile=/etc/x PANDORA_DATABASE_MAX_CONNS=40`, "", false},
	} {
		got, found, err := unitEnvValue("[Service]\n"+c.unit+"\n", key)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if got != c.want || found != c.found {
			t.Errorf("%s：得 %q %v，要 %q %v", c.name, got, found, c.want, c.found)
		}
	}
	for name, unit := range map[string]string{
		"引号没配对":      `Environment="PANDORA_DATABASE_MAX_CONNS=10`,
		"行尾反斜杠":      `Environment=PANDORA_DATABASE_MAX_CONNS=10 \`,
		"十六进制转义":     `Environment=PANDORA_DATABASE_MAX_CONNS=\x340`,
		"八进制转义":      `Environment=PANDORA_DATABASE_MAX_CONNS=\0640`,
		"Unicode 转义": `Environment=PANDORA_DATABASE_MAX_CONNS=\u00340`,
		"反斜杠加空格":     `Environment=A=x\ PANDORA_DATABASE_MAX_CONNS=40`,
	} {
		if _, _, err := unitEnvValue(unit, key); err == nil {
			t.Errorf("%s：应报错", name)
		}
	}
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
