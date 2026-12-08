package service

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 新账号按时段计数：第 k 段是 (end − k 天 − 6 小时, end − k 天]。时间放在 2001 年，避开别的用例的数据。
func TestSignupWindowsPG(t *testing.T) {
	e, ctx := newEnv(t)
	end := time.Date(2001, 1, 8, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, at := range []time.Time{
		end,                                      // k=0：右端点算
		end.Add(-5 * time.Hour),                  // k=0
		end.Add(-6*time.Hour + time.Microsecond), // k=0
		end.Add(-6 * time.Hour),                  // 左端点不算
		end.Add(-day),                            // k=1
		end.Add(-day - 7*time.Hour),              // 两段之间，不算
		end.Add(-2*day - time.Hour),              // k=2
		end.Add(time.Second),                     // 晚于 end，不算
	} {
		if err := e.exec(ctx, `INSERT INTO users (email, created_at) VALUES (?, ?)`, "win-"+uuid.NewString()+"@example.test", at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.svc.SignupWindows(ctx, end, 6*time.Hour, 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{3, 1, 1, 0}; !slices.Equal(got, want) {
		t.Fatalf("按时段计数 %v，想要 %v", got, want)
	}
}
