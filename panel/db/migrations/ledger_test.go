package migrations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"
)

// 账表的用例在真 PG 上跑，迁移来源换成这里造的假迁移；每个用例在 DSN 那个库里用自己的 schema（search_path）
// 与自己的账表 schema，不碰别的用例迁好的表与账。

func fakeMigration(table string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("-- +goose Up\nCREATE TABLE " + table + " (id int);\n\n-- +goose Down\nDROP TABLE IF EXISTS " + table + ";\n")}
}

// ours 是「本项目」的三个迁移；theirs 的 00002 与它同号同名、内容不同（别人自己构建的那一份）。
func ours() fstest.MapFS {
	return fstest.MapFS{
		"00001_alpha.sql": fakeMigration("t_alpha"),
		"00002_beta.sql":  fakeMigration("t_beta"),
		"00003_gamma.sql": fakeMigration("t_gamma"),
	}
}

func theirs() fstest.MapFS {
	m := ours()
	m["00002_beta.sql"] = fakeMigration("t_beta_other")
	return m
}

// useSource 把迁移来源换成 fsys，用例结束换回内嵌的。
func useSource(t *testing.T, fsys fstest.MapFS) {
	t.Helper()
	prev := source
	source = fsys
	t.Cleanup(func() { source = prev })
}

// schemaDB 在 DSN 的库里建一个用完即删的 schema，返回 search_path 指向它的连接。
func schemaDB(t *testing.T) *sql.DB {
	t.Helper()
	base := openTestDB(t)
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	schema := "ledger_t_" + hex.EncodeToString(b)
	ctx := context.Background()
	if _, err := base.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	prevLedger := ledgerSchema
	ledgerSchema = schema + "_ledger"
	t.Cleanup(func() {
		ledgerSchema = prevLedger
		_, _ = base.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_, _ = base.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schema+"_ledger CASCADE")
	})
	u, err := url.Parse(os.Getenv("PANDORA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// rawGoose 不经账表直接跑 goose：模拟 P4b 之前的程序或别人构建的程序。
func rawGoose(t *testing.T, db *sql.DB, fsys fstest.MapFS) *goose.Provider {
	t.Helper()
	p, err := goose.NewProvider(goose.DialectPostgres, db, fsys)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func verify(t *testing.T, db *sql.DB, upto int64) *Report {
	t.Helper()
	rep, err := Verify(context.Background(), db, upto)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	return rep
}

// problems 是报告里对不上的行，形如 "2:differs"，按版本排好。
func problems(rep *Report) []string {
	var out []string
	for _, p := range rep.Problems {
		out = append(out, formatProblem(p))
	}
	return out
}

func formatProblem(p Problem) string { return fmt.Sprintf("%d:%s", p.Version, p.Kind) }

func wantRefused(t *testing.T, err error, wantResult string) {
	t.Helper()
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("应当因对账拒绝，得到 %v", err)
	}
	if got := refused.Report.Result(refused.Confirmed); got != wantResult {
		t.Fatalf("拒绝的结论 = %s，期望 %s（%v）", got, wantResult, err)
	}
}

func ledgerRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		ledgerSQL(`SELECT version_id, how FROM {L} ORDER BY version_id, goose_id`))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v int64
		var how string
		if err := rows.Scan(&v, &how); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d:%s", v, how))
	}
	return out
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var ok bool
	if err := db.QueryRowContext(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// 本项目的程序从空库迁起：每一行都有账（applied），对账通过；退到底账表留着、账跟着清掉，再升上来照样通过。
func TestLedgerFreshUpDown(t *testing.T) {
	useSource(t, ours())
	db := schemaDB(t)
	ctx := context.Background()
	if rep := verify(t, db, 0); rep.DBVersion != 0 || rep.Result(0) != ResultOK || tableExists(t, db, ledgerSchema+".ledger") {
		t.Fatalf("空库：%+v；verify 不应建账表", rep)
	}
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := ledgerRows(t, db), []string{"1:applied", "2:applied", "3:applied"}; !slices.Equal(got, want) {
		t.Fatalf("账 = %v，期望 %v", got, want)
	}
	if rep := verify(t, db, 0); rep.DBVersion != 3 || rep.Result(0) != ResultOK {
		t.Fatalf("迁完：%+v", rep)
	}
	if err := DownTo(ctx, db, 1, 0); err != nil {
		t.Fatal(err)
	}
	if got := ledgerRows(t, db); !slices.Equal(got, []string{"1:applied"}) {
		t.Fatalf("退到 1 后账 = %v", got)
	}
	if err := DownOne(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if !tableExists(t, db, ledgerSchema+".ledger") || len(ledgerRows(t, db)) != 0 {
		t.Fatal("退到底后账表应还在、账应清空")
	}
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if rep := verify(t, db, 0); rep.Result(0) != ResultOK {
		t.Fatalf("再升上来：%v", problems(rep))
	}
}

// 库是 P4b 之前的程序迁的（没有账）：要确认变量等于库里的最高版本才放行；设错、没设都拒绝且什么都不记。
// 放行后补记为 confirmed，之后不再要确认。
func TestLedgerUnrecordedNeedsConfirmation(t *testing.T) {
	useSource(t, ours())
	db := schemaDB(t)
	ctx := context.Background()
	if _, err := rawGoose(t, db, ours()).UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	rep := verify(t, db, 0)
	if rep.DBVersion != 2 || rep.Result(0) != ResultNeedsConfirmation ||
		!slices.Equal(problems(rep), []string{"1:unrecorded", "2:unrecorded"}) {
		t.Fatalf("没有账：%+v", rep)
	}
	for _, confirmed := range []int64{0, 3, 1} {
		wantRefused(t, Up(ctx, db, confirmed), ResultNeedsConfirmation)
	}
	if tableExists(t, db, "t_gamma") || len(ledgerRows(t, db)) != 0 {
		t.Fatal("拒绝时不该执行迁移、不该记账")
	}
	if rep.Result(2) != ResultOK {
		t.Fatal("确认值等于库里最高版本时应放行")
	}
	if err := Up(ctx, db, 2); err != nil {
		t.Fatal(err)
	}
	if got, want := ledgerRows(t, db), []string{"1:confirmed", "2:confirmed", "3:applied"}; !slices.Equal(got, want) {
		t.Fatalf("账 = %v，期望 %v", got, want)
	}
	if rep := verify(t, db, 0); rep.Result(0) != ResultOK {
		t.Fatalf("补记之后：%v", problems(rep))
	}
}

// 同号不同内容：库里的 2 是别人那一份、账上记着它的 sha256 时，本项目的程序拒绝，确认变量放不过。
// 反过来，账上是本项目的、程序却是别人的，同样拒绝。
func TestLedgerSameVersionDifferentContent(t *testing.T) {
	useSource(t, theirs())
	db := schemaDB(t)
	ctx := context.Background()
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	useSource(t, ours())
	rep := verify(t, db, 0)
	if !slices.Equal(problems(rep), []string{"2:differs"}) || rep.Result(3) != ResultMismatch {
		t.Fatalf("同号不同内容：%v / %s", problems(rep), rep.Result(3))
	}
	wantRefused(t, Up(ctx, db, 3), ResultMismatch)
	wantRefused(t, DownTo(ctx, db, 0, 3), ResultMismatch)
	if !tableExists(t, db, "t_beta_other") {
		t.Fatal("拒绝的 down 不该动表")
	}
	// --upto 1 只看号不大于 1 的：回到只带 00001 的程序时这一行不归它管
	if rep := verify(t, db, 1); rep.Result(0) != ResultOK || rep.DBVersion != 3 {
		t.Fatalf("upto 1：%+v", rep)
	}
}

// 库里有这一版没有的版本（别的程序在空号上执行的迁移，或库比这一版新）：拒绝，确认变量放不过；
// upto 在它之下时不归这一版管。
func TestLedgerUnknownVersion(t *testing.T) {
	m := ours()
	delete(m, "00002_beta.sql")
	useSource(t, m)
	db := schemaDB(t)
	ctx := context.Background()
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	// 别人的程序在空号 2 上执行过一个迁移（goose 只插一行）
	if _, err := db.ExecContext(ctx, `INSERT INTO goose_db_version (version_id, is_applied) VALUES (2, true)`); err != nil {
		t.Fatal(err)
	}
	rep := verify(t, db, 0)
	if !slices.Equal(problems(rep), []string{"2:unknown"}) || rep.Result(rep.DBVersion) != ResultMismatch {
		t.Fatalf("空号上的外来迁移：%v", problems(rep))
	}
	wantRefused(t, Up(ctx, db, 3), ResultMismatch)
	if rep := verify(t, db, 1); rep.Result(0) != ResultOK {
		t.Fatalf("upto 1：%v", problems(rep))
	}
}

// 账以 (goose 行 id, 版本, tstamp) 为键：别的程序（回到的旧版本，或别人的）把 3 退掉再重跑，goose 行换了，旧账行不再作证，
// 要重新确认——内容相同也一样，账没法知道重跑的是哪一份。旧账行在下一次 up 时清掉。
func TestLedgerRerunByOtherProgramNeedsConfirmation(t *testing.T) {
	their3 := ours()
	their3["00003_gamma.sql"] = fakeMigration("t_gamma_other")
	for name, other := range map[string]fstest.MapFS{"same content": ours(), "their content": their3} {
		t.Run(name, func(t *testing.T) {
			useSource(t, ours())
			db := schemaDB(t)
			ctx := context.Background()
			if err := Up(ctx, db, 0); err != nil {
				t.Fatal(err)
			}
			p := rawGoose(t, db, other)
			if _, err := p.DownTo(ctx, 2); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Up(ctx); err != nil {
				t.Fatal(err)
			}
			rep := verify(t, db, 0)
			if !slices.Equal(problems(rep), []string{"3:unrecorded"}) || rep.Result(0) != ResultNeedsConfirmation {
				t.Fatalf("别的程序重跑之后：%v / %s", problems(rep), rep.Result(0))
			}
			wantRefused(t, DownOne(ctx, db, 0), ResultNeedsConfirmation)
			if err := Up(ctx, db, 3); err != nil {
				t.Fatal(err)
			}
			if got, want := ledgerRows(t, db), []string{"1:applied", "2:applied", "3:confirmed"}; !slices.Equal(got, want) {
				t.Fatalf("确认后账 = %v，期望 %v（旧账行应清掉）", got, want)
			}
		})
	}
}

// 迁移半途失败：失败之前执行成功的也记了账，修好后重跑不用确认。
func TestLedgerPartialFailureRerun(t *testing.T) {
	broken := ours()
	broken["00003_gamma.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT no_such_function();\n\n-- +goose Down\nSELECT 1;\n")}
	useSource(t, broken)
	db := schemaDB(t)
	ctx := context.Background()
	var partial *goose.PartialError
	if err := Up(ctx, db, 0); !errors.As(err, &partial) {
		t.Fatalf("应当半途失败，得到 %v", err)
	}
	if got, want := ledgerRows(t, db), []string{"1:applied", "2:applied"}; !slices.Equal(got, want) {
		t.Fatalf("半途失败后账 = %v，期望 %v", got, want)
	}
	useSource(t, ours())
	if err := Up(ctx, db, 0); err != nil {
		t.Fatalf("修好后重跑: %v", err)
	}
	if rep := verify(t, db, 0); rep.Result(0) != ResultOK || rep.DBVersion != 3 {
		t.Fatalf("重跑之后：%v", problems(rep))
	}
}

// 键里有 goose 行 id：goose 行换了 id、tstamp 照抄（别的程序删行重插、或从别处搬来的行），旧账行不作证。
// 也钉住「goose 已执行、账没记上」（进程在 goose 与记账之间被杀）：verify 判没有账，down 拒绝、什么都不退。
func TestLedgerRowWithoutMatchingKey(t *testing.T) {
	useSource(t, ours())
	db := schemaDB(t)
	ctx := context.Background()
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE goose_db_version SET id = id + 1000 WHERE version_id = 3`); err != nil {
		t.Fatal(err)
	}
	if rep := verify(t, db, 0); !slices.Equal(problems(rep), []string{"3:unrecorded"}) {
		t.Fatalf("goose 行 id 换了：%v", problems(rep))
	}
	if _, err := db.ExecContext(ctx, ledgerSQL(`DELETE FROM {L} WHERE version_id = 2`)); err != nil {
		t.Fatal(err)
	}
	rep := verify(t, db, 0)
	if !slices.Equal(problems(rep), []string{"2:unrecorded", "3:unrecorded"}) || rep.Result(0) != ResultNeedsConfirmation {
		t.Fatalf("账没记上：%v / %s", problems(rep), rep.Result(0))
	}
	wantRefused(t, DownOne(ctx, db, 0), ResultNeedsConfirmation)
	if !tableExists(t, db, "t_gamma") {
		t.Fatal("拒绝的 down 不该退迁移")
	}
}

// 账表或它的 schema 不是跑迁移的角色建的：verify 就报错（不等停服之后的 up 才发现），up 同样不执行。
// schema 与表的属主分开核：只核其中一个，另一个被别的角色占着的用例会变绿。
func TestLedgerForeignOwnerRejected(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup string // {S} 换成账表的 schema，{R} 换成别的角色
	}{
		{"schema 与表都属于别的角色", "CREATE SCHEMA {S} AUTHORIZATION {R}; SET ROLE {R}; CREATE TABLE {L} (goose_id bigint); RESET ROLE"},
		{"只有 schema 属于别的角色", "CREATE SCHEMA {S} AUTHORIZATION {R}; CREATE TABLE {L} (goose_id bigint)"},
		{"只有表属于别的角色", "CREATE SCHEMA {S}; GRANT CREATE ON SCHEMA {S} TO {R}; SET ROLE {R}; CREATE TABLE {L} (goose_id bigint); RESET ROLE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			useSource(t, ours())
			db := schemaDB(t)
			ctx := context.Background()
			role := ledgerSchema + "_r"
			t.Cleanup(func() {
				_, _ = db.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+ledgerSchema+" CASCADE")
				_, _ = db.ExecContext(context.Background(), "DROP ROLE IF EXISTS "+role)
			})
			setup := strings.NewReplacer("{R}", role, "{S}", ledgerSchema).Replace(c.setup)
			for _, q := range []string{"CREATE ROLE " + role + " NOLOGIN", "GRANT " + role + " TO current_user", ledgerSQL(setup)} {
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Verify(ctx, db, 0); err == nil || !strings.Contains(err.Error(), "属主不是跑迁移的角色") {
				t.Fatalf("verify 应因属主报错，得到 %v", err)
			}
			if err := Up(ctx, db, 0); err == nil || tableExists(t, db, "t_alpha") {
				t.Fatalf("up 应拒绝且什么都不执行，得到 %v", err)
			}
		})
	}
}

// 迁移锁被别的会话占着：verify 等到上限就报错，不算通过，也不无限等。
func TestLedgerVerifyLockTimeout(t *testing.T) {
	useSource(t, ours())
	db := schemaDB(t)
	ctx := context.Background()
	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		t.Fatal(err)
	}
	prev := verifyLockWait
	verifyLockWait = 300 * time.Millisecond
	t.Cleanup(func() { verifyLockWait = prev })
	start := time.Now()
	if _, err := Verify(ctx, db, 0); err == nil || !strings.Contains(err.Error(), "没拿到迁移锁") {
		t.Fatalf("应因等锁超时报错，得到 %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("等了 %s，没按上限放弃", d)
	}
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, lockID); err != nil {
		t.Fatal(err)
	}
	if rep := verify(t, db, 0); rep.Result(0) != ResultOK {
		t.Fatalf("锁放了之后：%v", problems(rep))
	}
}
