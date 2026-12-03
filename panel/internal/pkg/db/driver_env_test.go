package db

import (
	"os"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestWarnDriverEnv(t *testing.T) {
	warned := func() []observer.LoggedEntry {
		core, logs := observer.New(zap.WarnLevel)
		WarnDriverEnv(zap.New(core))
		return logs.All()
	}

	t.Setenv("PGSSLCERTMODE", "")
	if err := os.Unsetenv("PGSSLCERTMODE"); err != nil {
		t.Fatal(err)
	}
	if got := warned(); len(got) != 0 {
		t.Fatalf("没设置时不应告警，得到 %d 条", len(got))
	}

	// 显式的空值也会让 pgx 拒绝连接串，同样要告警
	for _, v := range []string{"", "bogus-mode-value"} {
		t.Setenv("PGSSLCERTMODE", v)
		got := warned()
		if len(got) != 1 || got[0].ContextMap()["env"] != "PGSSLCERTMODE" {
			t.Fatalf("值 %q：要一条带变量名的告警，得到 %+v", v, got)
		}
		if v != "" {
			for _, f := range got[0].Context {
				if strings.Contains(f.String, v) {
					t.Fatalf("告警不应记变量值：%+v", got[0].Context)
				}
			}
		}
	}
}
