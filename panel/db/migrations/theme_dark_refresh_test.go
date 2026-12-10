package migrations

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// 00215 只把深色组 10 个键还全是旧默认值的内置 paper 升到展示稿定稿值：先 Down 退回旧默认，
// 核对改过一个键的 paper 与带同样旧值的自定义主题 Up 后都不动，未改过的 paper 升级（其余键与浅色组原样），
// Down 再逐字节还原成升级前的 tokens。
func TestThemeDarkRefreshOnlyUpgradesUntouchedPaper(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00215_theme_dark_refresh.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	exec := func(step, q string, args ...any) {
		t.Helper()
		if _, err := transaction.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	tokens := func(code string) string {
		t.Helper()
		var raw string
		if err := transaction.QueryRowContext(ctx, `SELECT tokens::text FROM site_themes WHERE code = $1`, code).Scan(&raw); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		return raw
	}
	sameTokens := func(step, code, want string) {
		t.Helper()
		var same bool
		if err := transaction.QueryRowContext(ctx, `SELECT tokens = $2::jsonb FROM site_themes WHERE code = $1`, code, want).Scan(&same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Fatalf("%s: %s 的 tokens 被改了\n现在：%s\n应为：%s", step, code, tokens(code), want)
		}
	}
	parse := func(raw string) map[string]map[string]string {
		t.Helper()
		var m map[string]map[string]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	exec("down", down)
	oldPaper := tokens("paper")
	if got := parse(oldPaper)["dark"]["--bg"]; got != "#0e1210" {
		t.Fatalf("Down 后 paper 的深色 --bg = %q，应退回旧默认 #0e1210", got)
	}
	// 自定义主题照抄 paper 的旧默认值：只有 code = 'paper' 的内置主题才升级
	exec("seed custom", `INSERT INTO site_themes (code, name, tokens) SELECT 'mig-dark-custom', '照抄旧默认的自定义', tokens FROM site_themes WHERE code = 'paper'`)

	// 改过一个深色键的 paper 不动
	exec("savepoint", `SAVEPOINT edited`)
	exec("edit paper", `UPDATE site_themes SET tokens = jsonb_set(tokens, '{dark,--bg}', '"#123456"') WHERE code = 'paper'`)
	edited := tokens("paper")
	exec("up on edited", up)
	sameTokens("up on edited", "paper", edited)
	exec("rollback edited", `ROLLBACK TO SAVEPOINT edited`)

	exec("up", up)
	want := parse(oldPaper)
	maps.Copy(want["dark"], map[string]string{
		"--bg": "#0b0f0d", "--surface": "#171d19", "--surface-2": "#1e2520", "--surface-3": "#262e28",
		"--border": "#2f3832", "--border-strong": "#3b463e",
		"--text": "#eef2ee", "--text-2": "#b8c2bb", "--text-3": "#97a39b",
		"--lift": "0 0 0 1px rgba(255,255,255,.07),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)",
	})
	wantRaw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	sameTokens("up", "paper", string(wantRaw))
	sameTokens("up", "mig-dark-custom", oldPaper)

	exec("down again", down)
	sameTokens("down again", "paper", oldPaper)
	sameTokens("down again", "mig-dark-custom", oldPaper)
}
