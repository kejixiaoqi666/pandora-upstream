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
)

// manifestLine 与 install-lib.sh、upgrade.sh 校验清单行的正则同口径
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
