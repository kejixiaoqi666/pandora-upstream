package migrations

import (
	"io/fs"
	"regexp"
	"strconv"
	"testing"
)

// historicalGaps 是线上早已越过、不会再补的空号：00043 历史遗留，00121 在 11-10 改号到 00123。
// 新的空号不许出现，免得两个分支各占一个号、合并后靠空号掩盖撞号。
var historicalGaps = map[int]bool{43: true, 121: true}

var migrationName = regexp.MustCompile(`^(\d{5})_[a-z0-9_]+\.sql$`)

// TestVersionsUniqueAndContiguous 不要数据库：迁移号不重复、文件名合规、除历史空号外连续。
// 两个分支各自新增同号迁移，合进 main 时这里先红（2026-11-11 撞过 00137、00140）。
func TestVersionsUniqueAndContiguous(t *testing.T) {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	maxV := 0
	for _, n := range names {
		m := migrationName.FindStringSubmatch(n)
		if m == nil {
			t.Errorf("迁移文件名不合规（应为 5 位编号_小写下划线名.sql）：%s", n)
			continue
		}
		v, _ := strconv.Atoi(m[1])
		if prev, dup := seen[v]; dup {
			t.Errorf("迁移号 %05d 重复：%s 与 %s", v, prev, n)
		}
		seen[v] = n
		maxV = max(maxV, v)
	}
	for v := 1; v <= maxV; v++ {
		if _, ok := seen[v]; !ok && !historicalGaps[v] {
			t.Errorf("迁移号 %05d 空缺：新迁移要紧接当前最大号，不跳号", v)
		}
	}
}

func TestMaxVersionMatchesEmbeddedFiles(t *testing.T) {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var want int64
	for _, name := range names {
		m := migrationName.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		if v > want {
			want = v
		}
	}
	if got := MaxVersion(); got != want || got == 0 {
		t.Fatalf("最大迁移 %d，要 %d", got, want)
	}
}
