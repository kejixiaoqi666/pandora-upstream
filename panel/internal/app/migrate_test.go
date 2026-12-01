package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	migrations "github.com/aegispanel/aegis/db/migrations"
)

// manifestLine 与 build-release.sh 校验清单行的正则同口径
var manifestLine = regexp.MustCompile(`^[1-9][0-9]* [0-9]+_[A-Za-z0-9_.-]+\.sql [0-9a-f]{64}$`)

// TestMigrateManifest 钉住部署脚本依赖的契约：不读配置、不连库也能跑；每行「版本 文件名 sha256」，
// 按版本升序，覆盖源码目录里的每一个迁移文件，摘要是文件原始字节的 SHA-256。
func TestMigrateManifest(t *testing.T) {
	t.Setenv("PANDORA_DATABASE_MIGRATION_URL", "")
	cfg := filepath.Join(t.TempDir(), "no-such-config.yaml")
	cmd := newMigrateCmd(&cfg)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"manifest"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("migrate manifest: %v（stderr: %s）", err, errOut.String())
	}

	// 期望值直接从源码目录算，不经内嵌文件系统与被测代码
	paths, err := filepath.Glob("../../db/migrations/*.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("找不到迁移源文件：%v", err)
	}
	type row struct {
		v    int64
		line string
	}
	var want []row
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(p)
		v, err := strconv.ParseInt(strings.SplitN(name, "_", 2)[0], 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sum := sha256.Sum256(b)
		want = append(want, row{v, fmt.Sprintf("%d %s %s", v, name, hex.EncodeToString(sum[:]))})
	}
	sort.Slice(want, func(i, j int) bool { return want[i].v < want[j].v })

	got := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("清单 %d 行，源码目录有 %d 个迁移", len(got), len(want))
	}
	for i, line := range got {
		if !manifestLine.MatchString(line) {
			t.Errorf("第 %d 行格式不对：%q", i+1, line)
		}
		if line != want[i].line {
			t.Errorf("第 %d 行 = %q，期望 %q", i+1, line, want[i].line)
		}
	}
	if !strings.HasPrefix(got[0], "1 00001_") {
		t.Errorf("版本号应去掉前导零、从 1 开始：%q", got[0])
	}
}

// TestMigrateVerifyOutput 钉住部署脚本认的契约：最后一行 verify-result 与退出码 0 / 3 / 4；
// 只有没有账的行时，确认值等于库里最高版本才 ok，设错仍是 needs-confirmation；有对不上的行时确认值放不过。
func TestMigrateVerifyOutput(t *testing.T) {
	unrecorded := migrations.Problem{Kind: migrations.ProblemUnrecorded, GooseID: 11, Version: 7, Tstamp: "2026-01-02 03:04:05", File: "00007_x.sql"}
	differs := migrations.Problem{Kind: migrations.ProblemDiffers, GooseID: 5, Version: 4, Tstamp: "2026-01-01 00:00:00",
		File: "00004_y.sql", SHA256: strings.Repeat("a", 64), LedgerFile: "00004_y.sql", LedgerSHA256: strings.Repeat("b", 64)}
	cases := []struct {
		name      string
		rep       migrations.Report
		confirmed int64
		last      string
		code      int
	}{
		{"clean", migrations.Report{DBVersion: 9}, 0, "verify-result: ok", 0},
		{"unrecorded", migrations.Report{DBVersion: 9, Problems: []migrations.Problem{unrecorded}}, 0, "verify-result: needs-confirmation 9", 3},
		{"wrong confirmation", migrations.Report{DBVersion: 9, Problems: []migrations.Problem{unrecorded}}, 7, "verify-result: needs-confirmation 9", 3},
		{"confirmed", migrations.Report{DBVersion: 9, Problems: []migrations.Problem{unrecorded}}, 9, "verify-result: ok", 0},
		{"mismatch", migrations.Report{DBVersion: 9, Problems: []migrations.Problem{differs, unrecorded}}, 9, "verify-result: mismatch", 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := verifyOutput(&c.rep, c.confirmed)
			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if got := lines[len(lines)-1]; got != c.last {
				t.Fatalf("最后一行 = %q，期望 %q\n%s", got, c.last, out)
			}
			code := 0
			if err != nil {
				code = exitCode(err)
			}
			if code != c.code {
				t.Fatalf("退出码 = %d，期望 %d", code, c.code)
			}
			for _, p := range c.rep.Problems {
				if !strings.Contains(out, fmt.Sprintf("版本 %d（goose 行 id %d", p.Version, p.GooseID)) {
					t.Errorf("没逐行列出版本 %d：\n%s", p.Version, out)
				}
			}
		})
	}
}

// PANDORA_MIGRATIONS_VERIFIED 只认正整数：写错的值不能被当成「没设」悄悄继续，也不能被当成某个版本
func TestMigrationsVerifiedParse(t *testing.T) {
	for raw, want := range map[string]int64{"": 0, "42": 42} {
		t.Setenv("PANDORA_MIGRATIONS_VERIFIED", raw)
		if got, err := migrationsVerified(); err != nil || got != want {
			t.Fatalf("%q → %d, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"0", "-3", "4x", " 42"} {
		t.Setenv("PANDORA_MIGRATIONS_VERIFIED", raw)
		if _, err := migrationsVerified(); err == nil {
			t.Fatalf("%q 应当报错", raw)
		}
	}
}
