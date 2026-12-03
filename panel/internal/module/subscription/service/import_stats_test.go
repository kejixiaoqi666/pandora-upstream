package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestImportField(t *testing.T) {
	for _, c := range []struct{ kind, arg, want string }{
		{"view", "ios", "view:ios"},
		{"view", "weird", "view:other"},
		{"copy", "", "copy"},
		{"open", "stash", "open:stash"},
		{"open", "unknown-app", ""},
		{"bogus", "x", ""},
	} {
		if got := importField(c.kind, c.arg); got != c.want {
			t.Errorf("%s/%s：应为 %q，得到 %q", c.kind, c.arg, c.want, got)
		}
	}
}

func TestParseCount(t *testing.T) {
	if parseCount("123") != 123 || parseCount("") != 0 || parseCount("1x") != 0 {
		t.Fatal("parseCount")
	}
}

func TestImportStatsRoundTrip(t *testing.T) {
	mr := miniredis.RunT(t)
	s := &Service{now: func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) }}
	s.UseImportStats(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	ctx := context.Background()
	s.NoteImportView(ctx, "ios")
	s.NoteImportView(ctx, "ios")
	s.NoteImportView(ctx, "other")
	s.noteImport(ctx, "copy", "")
	s.noteImport(ctx, "open", "stash")
	s.noteImport(ctx, "open", "nonsense")
	days, err := s.ImportStats(ctx, 3)
	if err != nil || len(days) != 3 {
		t.Fatalf("days=%d err=%v", len(days), err)
	}
	d := days[0]
	if d.Date != "2026-11-03" || d.Views["ios"] != 2 || d.Views["other"] != 1 || d.Copies != 1 || d.Opens["stash"] != 1 || len(d.Opens) != 1 {
		t.Fatalf("今天的统计不对：%+v", d)
	}
	if len(days[1].Views) != 0 {
		t.Fatal("前一天应为空")
	}
	if ttl := mr.TTL(importKeyPrefix + "2026-11-03"); ttl <= 0 {
		t.Fatal("统计键应带过期")
	}
}
