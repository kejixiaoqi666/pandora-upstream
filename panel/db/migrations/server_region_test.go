package migrations

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// 00189 把 servers.region 的自由文本回填成 region_code + city：先退回 00189 造几种写法的存量，Up 后核对代码与城市
// （与 node/service 的 TestParseServerRegion 是同一批输入），再 Down 核对原文原样回来、升级后新写的行由「代码 城市」拼回。
func TestServerRegionBackfill(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	source, err := files.ReadFile("00189_server_region_code_city.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	exec := func(step, q string, args ...any) {
		t.Helper()
		if _, err := transaction.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	exec("down", down)

	cases := []struct{ in, code, city string }{
		{"MY", "MY", ""},
		{"my kuala lumpur", "MY", "kuala lumpur"},
		{"Malaysia Kuala Lumpur", "MY", "Kuala Lumpur"},
		{"United States California Los Angeles", "US", "Los Angeles"},
		{"united   states  california  los angeles ", "US", "los angeles"},
		{"USA New York", "US", "New York"},
		{"US, Los Angeles", "US", "Los Angeles"},
		{"Hong Kong", "HK", ""},
		{"hong kong Kowloon", "HK", "Kowloon"},
		{"HongKong", "HK", ""},
		{"  台湾  台北市 ", "TW", "台北市"},
		{"Taiwan Taipei", "TW", "Taipei"},
		{"中国 台湾省 台北市", "TW", "台北市"},
		{"中国 香港特别行政区 香港", "HK", ""},
		{"中国香港", "HK", ""},
		{"中国 广东省 深圳市", "CN", "深圳市"},
		{"日本东京", "JP", "东京"},
		{"UK London", "GB", "London"},
		{"United Kingdom England London", "GB", "London"},
		{"South Korea Seoul", "KR", "Seoul"},
		{"Korea", "KR", ""},
		{"India", "IN", ""},
		{"Indiana Jones", "", ""},
		{"印度尼西亚 雅加达", "ID", "雅加达"},
		{"SG Singapore", "SG", ""},
		{"Germany Hesse Frankfurt am Main", "DE", "Frankfurt am Main"},
		{"Austria Vienna", "AT", "Vienna"},
		{"日本\u00a0东京", "JP", "东京"},
		{"US\u00a0Los Angeles", "US", "Los Angeles"},
		{"中国\u3000广东省\u3000深圳市", "CN", "深圳市"},
		{"US New York City", "US", "New York City"},
		{"US Washington DC", "US", "Washington DC"},
		{"US California Los Angeles", "US", "California Los Angeles"},
		{"CN 广东省 深圳市", "CN", "广东省 深圳市"},
		{"Germany Berlin Mitte", "DE", "Mitte"},
		{"NY", "", ""},
		{"火星 基地", "", ""},
	}
	for i, c := range cases {
		exec("seed", `INSERT INTO servers (name, region) VALUES ($1, $2)`, "mig-region-"+string(rune('a'+i)), c.in)
	}
	exec("seed null", `INSERT INTO servers (name) VALUES ('mig-region-null')`)

	exec("up", up)
	for i, c := range cases {
		var code sql.NullString
		var city string
		if err := transaction.QueryRowContext(ctx, `SELECT region_code, city FROM servers WHERE name = $1`,
			"mig-region-"+string(rune('a'+i))).Scan(&code, &city); err != nil {
			t.Fatal(err)
		}
		if code.String != c.code || city != c.city || code.Valid != (c.code != "") {
			t.Errorf("回填 %q = %v %q；want %q %q", c.in, code, city, c.code, c.city)
		}
	}
	var nullCode sql.NullString
	if err := transaction.QueryRowContext(ctx, `SELECT region_code FROM servers WHERE name = 'mig-region-null'`).Scan(&nullCode); err != nil || nullCode.Valid {
		t.Fatalf("没有地区的行应留空：%v %v", nullCode, err)
	}
	// 只有城市没有代码进不了库
	if _, err := transaction.ExecContext(ctx, `SAVEPOINT shape`); err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO servers (name, city) VALUES ('mig-region-shape', '东京')`); err == nil {
		t.Fatal("city without region_code accepted")
	}
	if _, err := transaction.ExecContext(ctx, `ROLLBACK TO SAVEPOINT shape`); err != nil {
		t.Fatal(err)
	}
	// 升级后新写的行：代码只写新列，region 留空
	exec("new row", `INSERT INTO servers (name, region_code, city) VALUES ('mig-region-new', 'JP', '大阪'), ('mig-region-new2', 'SG', ''),
		('mig-region-new3', 'US', 'New York City'), ('mig-region-new4', 'CN', '广东省 深圳市')`)

	exec("down again", down)
	for i, c := range cases {
		var region string
		if err := transaction.QueryRowContext(ctx, `SELECT region FROM servers WHERE name = $1`, "mig-region-"+string(rune('a'+i))).Scan(&region); err != nil {
			t.Fatal(err)
		}
		if region != c.in {
			t.Errorf("Down 后原文应原样回来：%q，得到 %q", c.in, region)
		}
	}
	for name, want := range map[string]string{"mig-region-new": "JP 大阪", "mig-region-new2": "SG", "mig-region-new3": "US New York City", "mig-region-new4": "CN 广东省 深圳市"} {
		var region sql.NullString
		if err := transaction.QueryRowContext(ctx, `SELECT region FROM servers WHERE name = $1`, name).Scan(&region); err != nil {
			t.Fatal(err)
		}
		if region.String != want {
			t.Errorf("升级后新写的行 Down 后应拼成 %q，得到 %v", want, region)
		}
	}
	var stillNull sql.NullString
	if err := transaction.QueryRowContext(ctx, `SELECT region FROM servers WHERE name = 'mig-region-null'`).Scan(&stillNull); err != nil || stillNull.Valid {
		t.Fatalf("没有地区的行 Down 后应仍为 NULL：%v %v", stillNull, err)
	}
	exec("up again", up)
	// 升级后新写的行 Down 拼成「代码 城市」，再 Up 应得回同样的代码与城市（城市里有州名、省名也不去掉）
	for name, want := range map[string][2]string{
		"mig-region-new": {"JP", "大阪"}, "mig-region-new2": {"SG", ""}, "mig-region-new3": {"US", "New York City"},
		"mig-region-new4": {"CN", "广东省 深圳市"}, // 全汉字多段也不丢省名
	} {
		var code, city string
		if err := transaction.QueryRowContext(ctx, `SELECT region_code, city FROM servers WHERE name = $1`, name).Scan(&code, &city); err != nil {
			t.Fatal(err)
		}
		if code != want[0] || city != want[1] {
			t.Errorf("%s Down 再 Up 应仍是 %q %q，得到 %q %q", name, want[0], want[1], code, city)
		}
	}
}
