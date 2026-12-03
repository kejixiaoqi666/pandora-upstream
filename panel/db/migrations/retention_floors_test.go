package migrations

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"testing"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

// 清理与压缩函数里写死的「最近 N 天不动」是最后一道闸，和代码里的数只能有一个口径（P5 查到 00142 写死 31 与 3 天、
// 代码里另有常量，没有守卫）：闸等于后台「数据保留」设置的下限，或等于代码里同名常量。改了任何一边，这里变红。
// 读的是当前生效的函数体（迁到最新），不靠迁移文件的文本。
func TestRetentionFloorsMatchCode(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := Up(ctx, db, 0); err != nil {
		t.Fatalf("up: %v", err)
	}
	minOf := func(field string) int {
		for _, it := range settingssvc.RetentionItems {
			if it.Field == field {
				return it.Min
			}
		}
		t.Fatalf("设置里没有 %s", field)
		return 0
	}
	want := map[string][]int{
		"purge_node_traffic_reports":     {minOf(settingssvc.RetentionTrafficReports), usagesvc.ProblemReportDays},
		"trim_node_traffic_reports":      {usagesvc.ReportDetailDays},
		"purge_node_traffic_report_keys": {usagesvc.ReportKeyDays},
		"purge_node_metrics":             {minOf(settingssvc.RetentionMetrics)},
		"thin_node_metrics":              {nodesvc.MetricsRawDays, nodesvc.MetricsFineDays},
		"purge_subscription_fetch_log":   {minOf(settingssvc.RetentionFetchLog)},
		"purge_audit_events":             {minOf(settingssvc.RetentionAudit)},
		"purge_audit_session_events":     {minOf(settingssvc.RetentionAuditSession)},
		"purge_guard_gateway_history":    {minOf(settingssvc.RetentionGuardRollup)},
		"purge_audit_reports":            {accesssvc.AuditReportRetentionDays},
		"purge_audit_daily":              {accesssvc.AuditDailyRetentionDays},
	}
	days := regexp.MustCompile(`now\(\) - interval '(\d+) days?'`)
	for fn, w := range want {
		var def string
		if err := db.QueryRowContext(ctx, `SELECT pg_get_functiondef(p.oid) FROM pg_proc p
			JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' AND p.proname = $1`, fn).Scan(&def); err != nil {
			t.Fatalf("%s: %v", fn, err)
		}
		var got []int
		for _, m := range days.FindAllStringSubmatch(def, -1) {
			n, _ := strconv.Atoi(m[1])
			got = append(got, n)
		}
		slices.Sort(got)
		w = slices.Clone(w)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s 的闸是 %v 天，代码里是 %v 天", fn, got, w)
		}
	}
}
