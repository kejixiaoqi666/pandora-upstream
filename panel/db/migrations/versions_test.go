package migrations

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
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
	// 朋友生产库已应用的套餐版本连接数上限（12-01 收编，原样放入；原来的 00179_purge_fill_gaps 顺延，现在是 00202）
	"00179_plan_max_conns.sql": "19dbf681c2357e9198842546052c37ac85fb173caf22038311b3ced2a5a9a2f8",
	// 朋友生产库已应用的链式组路由组与成员路由组（12-01 收编，原样放入；原来的 00180、00181 顺延，现在是 00209、00210）
	"00180_chain_group_route.sql":        "37ff8d5e4022eed053a4f7ce6aeebad18a7fa1e2515b22212613b8732d79c0b1",
	"00181_chain_member_route_group.sql": "d833e4e5bc794788b8b3bbe322351a476c1926891a16e68a7fec0abb484f6135",
	// 朋友生产库已应用的链式组落地关掉的路由规则与独立节点单独计流量（12-02 收编，原样放入；原来的 00182–00209 整体顺延 2 号）
	"00182_chain_member_route_rules_off.sql": "40bffbd19aade2af8b5a7771d859d98393b33324093700395fff5dd535b64465",
	"00183_node_grant_traffic.sql":           "556987532ae6c1919800daa2d0bd3e2d879cad805c6788b68ad6643fc41bf237",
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

// manifestGolden 是全部迁移的「版本 文件名 sha256」清单，格式同 pandora migrate manifest 的输出。
// frozenFiles 只核对表里列出的文件，在同一个改动里删掉一条、再改那个文件，它就不报；金样逐条核对每个文件，
// 所以新增、删除、改名、改内容（含冻结的文件）都要同时改金样，改动在 diff 里看得见。
// 新增或改了迁移后在 panel/ 下重新生成：go run ./cmd/pandora migrate manifest > db/migrations/testdata/manifest.golden
const manifestGolden = "testdata/manifest.golden"

func TestManifestMatchesGolden(t *testing.T) {
	raw, err := os.ReadFile(manifestGolden)
	if err != nil {
		t.Fatal(err)
	}
	golden := map[string]string{} // 文件名 → sha256
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || migrationName.FindStringSubmatch(f[1]) == nil {
			t.Fatalf("%s 第 %d 行不是「版本 文件名 sha256」：%q", manifestGolden, i+1, line)
		}
		if v, _ := strconv.Atoi(f[1][:5]); strconv.Itoa(v) != f[0] {
			t.Errorf("%s 第 %d 行的版本 %s 与文件名 %s 对不上", manifestGolden, i+1, f[0], f[1])
		}
		if _, dup := golden[f[1]]; dup {
			t.Errorf("%s 里 %s 出现了两次", manifestGolden, f[1])
		}
		golden[f[1]] = f[2]
	}
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	const regen = "（在 panel/ 下 go run ./cmd/pandora migrate manifest > db/migrations/" + manifestGolden + "）"
	for _, name := range names {
		b, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprintf("%x", sha256.Sum256(b))
		want, ok := golden[name]
		switch {
		case !ok:
			t.Errorf("%s 不在金样里：新增或改名的迁移要重新生成金样%s", name, regen)
		case got != want:
			t.Errorf("%s 的内容与金样不同（sha256 %s，金样 %s）：确实要改的（还没发布、不是 frozenFiles 里的）重新生成金样%s", name, got, want, regen)
		}
		delete(golden, name)
	}
	for name := range golden {
		t.Errorf("金样里有 %s，迁移目录里没有：删掉或改名了迁移，重新生成金样%s", name, regen)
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
