package dbbackup

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"
	"time"
)

// 远端留存：近 14 天每份都留；再往前 8 周每周留最新一份；再往前 12 个月每月留最新一份；更旧的删。
// 最新一份不管多旧都留（备份停了很久，远端至少还有一份）。
func TestRemoteRetention(t *testing.T) {
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	id := func(d time.Time) string { return d.Format("20060102T150405Z") }
	var ids []string
	for d := 0; d < 500; d++ { // 每天一份，500 天
		ids = append(ids, id(now.AddDate(0, 0, -d).Add(-time.Hour)))
	}
	drop := RemoteRetention(ids, now)
	kept := map[string]bool{}
	for _, x := range ids {
		kept[x] = true
	}
	for _, x := range drop {
		delete(kept, x)
	}
	for d := 0; d < RemoteDailyDays; d++ {
		if !kept[id(now.AddDate(0, 0, -d).Add(-time.Hour))] {
			t.Fatalf("近 %d 天的每一份都该留，第 %d 天被删了", RemoteDailyDays, d)
		}
	}
	// 14 到 56 天之间：每个 ISO 周恰好一份（周内最新的）
	weeks := map[string]int{}
	months := map[string]int{}
	for x := range kept {
		at, _ := time.Parse("20060102T150405Z", x)
		if at.Before(now.AddDate(0, 0, -RemoteDailyDays)) && !at.Before(now.AddDate(0, 0, -7*RemoteWeeklyWeeks)) {
			y, w := at.ISOWeek()
			weeks[fmt.Sprintf("%d-W%02d", y, w)]++
		}
		if at.Before(now.AddDate(0, -RemoteMonthlyMonths, 0)) {
			t.Fatalf("12 个月以前的不该留：%s", x)
		}
		months[at.Format("2006-01")]++
	}
	for k, n := range weeks {
		if n > 2 { // 跨 14 天边界的那一周可能有一份按天留、一份按周留
			t.Fatalf("周 %s 留了 %d 份", k, n)
		}
	}
	if len(kept) > RemoteDailyDays+RemoteWeeklyWeeks+RemoteMonthlyMonths+1 {
		t.Fatalf("留了 %d 份，超过上限", len(kept))
	}
	if len(kept) < RemoteDailyDays+RemoteMonthlyMonths {
		t.Fatalf("只留了 %d 份", len(kept))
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
	for d := 0; d < remoteDeleteMax+50; d++ {
		put("pandora-postgres-" + now.AddDate(-2, 0, -d).Format("20060102T150405Z") + ".dump.age")
	}
	put("pandora-postgres-" + newest + ".dump.age")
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
	if len(server.objects) != 1 {
		t.Fatalf("应只剩最新一份：%v", len(server.objects))
	}
}
