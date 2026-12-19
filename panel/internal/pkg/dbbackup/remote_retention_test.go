package dbbackup

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"
	"time"
)

// 远端留存：2 天内每份都留；再往前每天（UTC 日）留最新一份、到 14 天；再往前 8 周每周留最新一份；再往前 12 个月每月留最新一份；
// 更旧的删。最新一份不管多旧都留（备份停了很久，远端至少还有一份）。
func TestRemoteRetention(t *testing.T) {
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	id := func(d time.Time) string { return d.Format("20060102T150405Z") }
	var ids []string
	start := time.Date(2026, 11, 30, 2, 17, 0, 0, time.UTC)
	for h := 0; h < 500*24; h++ { // 每小时一份（每小时 17 分），500 天
		ids = append(ids, id(start.Add(-time.Duration(h)*time.Hour)))
	}
	drop := RemoteRetention(ids, now)
	kept := map[string]bool{}
	for _, x := range ids {
		kept[x] = true
	}
	for _, x := range drop {
		delete(kept, x)
	}
	// 14 天内：每天留下的恰好是「那天 2 天内的每一份」加上「那天最新的一份」。
	// 2 天的分界落在 11-28 03:00：那天 03:17 起的都留，00:17–02:17 删（那天最新的 23:17 已在 2 天内）
	hourlyFrom := now.AddDate(0, 0, -RemoteHourlyDays)
	dailyFrom := now.AddDate(0, 0, -RemoteDailyDays)
	want, got := map[string]map[string]bool{}, map[string]map[string]bool{}
	newestOfDay := map[string]string{}
	for _, x := range ids {
		at, _ := time.Parse("20060102T150405Z", x)
		day := at.Format("2006-01-02")
		if at.Before(dailyFrom) {
			continue
		}
		if want[day] == nil {
			want[day], got[day] = map[string]bool{}, map[string]bool{}
		}
		if !at.Before(hourlyFrom) {
			want[day][x] = true
		}
		if x > newestOfDay[day] {
			newestOfDay[day] = x
		}
		if kept[x] {
			got[day][x] = true
		}
	}
	for day, x := range newestOfDay {
		want[day][x] = true
	}
	for day := range want {
		if fmt.Sprint(sortedKeys(want[day])) != fmt.Sprint(sortedKeys(got[day])) {
			t.Fatalf("%s 应留 %v，实际留 %v", day, sortedKeys(want[day]), sortedKeys(got[day]))
		}
	}
	if len(got["2026-11-28"]) != 21 || !got["2026-11-28"]["20261128T031700Z"] || got["2026-11-28"]["20261128T021700Z"] {
		t.Fatalf("2 天分界那天应留 03:17–23:17 共 21 份：%v", sortedKeys(got["2026-11-28"]))
	}
	// 14 到 56 天之间：每个 ISO 周至多两份（跨 14 天边界的那一周可能有一份按天留、一份按周留）
	weeks := map[string]int{}
	for x := range kept {
		at, _ := time.Parse("20060102T150405Z", x)
		if at.Before(dailyFrom) && !at.Before(now.AddDate(0, 0, -7*RemoteWeeklyWeeks)) {
			y, w := at.ISOWeek()
			weeks[fmt.Sprintf("%d-W%02d", y, w)]++
		}
		if at.Before(now.AddDate(0, -RemoteMonthlyMonths, 0)) {
			t.Fatalf("12 个月以前的不该留：%s", x)
		}
	}
	for k, n := range weeks {
		if n > 2 {
			t.Fatalf("周 %s 留了 %d 份", k, n)
		}
	}
	if limit := 24*RemoteHourlyDays + RemoteDailyDays + RemoteWeeklyWeeks + RemoteMonthlyMonths + 1; len(kept) > limit {
		t.Fatalf("留了 %d 份，超过上限 %d", len(kept), limit)
	}

	// 只剩很旧的几份：最新一份照留，其余按月
	old := []string{id(now.AddDate(-2, 0, 0)), id(now.AddDate(-3, 0, 0))}
	if got := RemoteRetention(old, now); !slices.Equal(got, []string{old[1]}) {
		t.Fatalf("只剩旧备份时最新一份要留：删 %v", got)
	}
	if got := RemoteRetention(nil, now); len(got) != 0 {
		t.Fatalf("空目录：%v", got)
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PruneRemote 经 PROPFIND 列目录，三种对象一起删，最新一份与不是本工具的文件不碰。
func TestPruneRemoteDeletesOnlyExpiredOwnObjects(t *testing.T) {
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	server := &memoryWebDAV{objects: map[string][]byte{}}
	put := func(name string) { server.objects["/pandora/"+name] = []byte("x") }
	newest := "20250101T031700Z" // 很久没备份：最新一份也很旧
	older := "20240101T031700Z"
	for _, id := range []string{newest, older} {
		for _, suf := range []string{".dump.age", ".dump.age.sha256", ".manifest.json"} {
			put("pandora-postgres-" + id + suf)
		}
	}
	put("someone-else.tar.gz")
	put("pandora-postgres-full-20240101T031700Z.dump.age")
	n, err := testWebDAVClient(server).PruneRemote(context.Background(), now)
	if err != nil || n != 1 {
		t.Fatalf("应删 1 份：%d %v", n, err)
	}
	var left []string
	for p := range server.objects {
		left = append(left, p)
	}
	sort.Strings(left)
	want := []string{
		"/pandora/pandora-postgres-20250101T031700Z.dump.age",
		"/pandora/pandora-postgres-20250101T031700Z.dump.age.sha256",
		"/pandora/pandora-postgres-20250101T031700Z.manifest.json",
		"/pandora/pandora-postgres-full-20240101T031700Z.dump.age",
		"/pandora/someone-else.tar.gz",
	}
	if !slices.Equal(left, want) {
		t.Fatalf("剩下 %v", left)
	}

	// 积压很多份（初次启用）：一次只删最旧的 remoteDeleteMax 份，下一次接着删，最新一份始终在
	server = &memoryWebDAV{objects: map[string][]byte{}}
	putAll := func(id string) {
		for _, suf := range remoteObjectSuffixes {
			put("pandora-postgres-" + id + suf)
		}
	}
	for d := 0; d < remoteDeleteMax+50; d++ {
		putAll(now.AddDate(-2, 0, -d).Format("20060102T150405Z"))
	}
	putAll(newest)
	client := testWebDAVClient(server)
	if n, err := client.PruneRemote(context.Background(), now); err != nil || n != remoteDeleteMax {
		t.Fatalf("第一次应删 %d 份：%d %v", remoteDeleteMax, n, err)
	}
	if _, ok := server.objects["/pandora/pandora-postgres-"+now.AddDate(-2, 0, 0).Format("20060102T150405Z")+".dump.age"]; !ok {
		t.Fatal("第一次应先删最旧的，较新的留到下一次")
	}
	if n, err := client.PruneRemote(context.Background(), now); err != nil || n != 50 {
		t.Fatalf("第二次应删剩下的 50 份：%d %v", n, err)
	}
	if len(server.objects) != len(remoteObjectSuffixes) {
		t.Fatalf("应只剩最新一份：%v", len(server.objects))
	}
}

// 上传中途失败留下的残件（只传上了归档、或少了清单）不占当天的名额：同一天较早的完整备份照留；
// 残件自己在 14 天内留着，更旧的删；远端一份完整的都没有时残件一件不删。
func TestPruneRemotePartialDoesNotTakeTheDay(t *testing.T) {
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	server := &memoryWebDAV{objects: map[string][]byte{}}
	put := func(id string, sufs ...string) {
		for _, suf := range sufs {
			server.objects["/pandora/pandora-postgres-"+id+suf] = []byte("x")
		}
	}
	put("20261130T021700Z", remoteObjectSuffixes...)         // 今天，完整
	put("20261126T221700Z", remoteObjectSuffixes...)         // 4 天前，完整
	put("20261126T231700Z", ".dump.age")                     // 同一天更晚，只传上了归档
	put("20261126T211700Z", remoteObjectSuffixes...)         // 同一天更早，完整：该删
	put("20261101T031700Z", ".dump.age", ".dump.age.sha256") // 29 天前的残件：该删
	if n, err := testWebDAVClient(server).PruneRemote(context.Background(), now); err != nil || n != 2 {
		t.Fatalf("应删 2 份：%d %v", n, err)
	}
	for _, name := range []string{
		"20261130T021700Z.manifest.json", "20261126T221700Z.dump.age", "20261126T221700Z.manifest.json",
		"20261126T231700Z.dump.age",
	} {
		if _, ok := server.objects["/pandora/pandora-postgres-"+name]; !ok {
			t.Fatalf("%s 不该删：剩 %v", name, sortedKeys(objectSet(server)))
		}
	}
	for _, id := range []string{"20261126T211700Z", "20261101T031700Z"} {
		for _, suf := range remoteObjectSuffixes {
			if _, ok := server.objects["/pandora/pandora-postgres-"+id+suf]; ok {
				t.Fatalf("%s%s 该删", id, suf)
			}
		}
	}

	// 一份完整的都没有：很旧的残件也留着
	server = &memoryWebDAV{objects: map[string][]byte{}}
	put("20250101T031700Z", ".dump.age")
	if n, err := testWebDAVClient(server).PruneRemote(context.Background(), now); err != nil || n != 0 || len(server.objects) != 1 {
		t.Fatalf("没有完整备份时残件不该删：%d %v %d", n, err, len(server.objects))
	}
}

func objectSet(s *memoryWebDAV) map[string]bool {
	out := map[string]bool{}
	for k := range s.objects {
		out[k] = true
	}
	return out
}
