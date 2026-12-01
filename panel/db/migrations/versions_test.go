package migrations

import (
	"crypto/sha256"
	"fmt"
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

// frozenFiles 是别处的生产库已经执行过、文件内容必须与那边二进制里嵌的逐字节相同的迁移（收编时按内容哈希核对过；
// goose 运行时只按版本号记，不核对内容，所以改了文件也不会报错，只能靠这里钉住）。
// 连注释、空白都不能改：全仓删注释一类的批量提交也会让它变红。要改结构就另写一个迁移。
var frozenFiles = map[string]string{
	// 朋友生产库已应用的分流规则审计（11-30 收编，原样放入）
	"00178_route_audit.sql": "1607b2e02be0044c63bdd27d15f74f4648aa6bf06303fa8cf6e513c3f210e4f3",
	// 朋友生产库已应用的套餐版本连接数上限（12-01 收编，原样放入；原来的 00179_purge_fill_gaps 顺延到 00200）
	"00179_plan_max_conns.sql": "19dbf681c2357e9198842546052c37ac85fb173caf22038311b3ced2a5a9a2f8",
	// 朋友生产库已应用的链式组路由组与成员路由组（12-01 收编，原样放入；原来的 00180、00181 顺延到 00207、00208）
	"00180_chain_group_route.sql":        "37ff8d5e4022eed053a4f7ce6aeebad18a7fa1e2515b22212613b8732d79c0b1",
	"00181_chain_member_route_group.sql": "d833e4e5bc794788b8b3bbe322351a476c1926891a16e68a7fec0abb484f6135",
}

func TestFrozenFilesUnchanged(t *testing.T) {
	for name, want := range frozenFiles {
		b, err := files.ReadFile(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != want {
			t.Errorf("%s 的内容变了（sha256 %s，应为 %s）：这个迁移已在别处的生产库执行过，文件一个字节都不能改", name, got, want)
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
