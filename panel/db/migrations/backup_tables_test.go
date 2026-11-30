package migrations

import (
	"context"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/dbbackup"
)

// 核心备份只带结构的表（dbbackup.TelemetryTables）：每张都真实存在（改名、删表后这里变红，不会悄悄把一张表的数据带进或漏出备份）；
// 不在清单里的表没有外键指向清单里的表：pg_restore 先灌数据再建外键，被指向的表是空的，外键就建不上，整份备份恢复失败。
func TestBackupTelemetryTables(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := Up(ctx, db); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, name := range dbbackup.TelemetryTables {
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, name).Scan(&ok); err != nil || !ok {
			t.Errorf("清单里的表 %s 不存在：%v", name, err)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT conrelid::regclass::text, confrelid::regclass::text FROM pg_constraint
		WHERE contype = 'f' AND connamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(dbbackup.TelemetryTables, to) && !slices.Contains(dbbackup.TelemetryTables, from) {
			t.Errorf("%s 有外键指向只备结构的 %s：恢复核心备份时这条外键建不上", from, to)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
