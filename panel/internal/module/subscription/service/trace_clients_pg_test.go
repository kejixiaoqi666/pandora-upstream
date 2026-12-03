package service

import (
	"testing"
	"time"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
)

// 客户端排行：同一次扫描按客户端家族、按返回结果各汇总，来源与账号在行内去重（包里别的用例可能留了数据，按「至少」断言）。
func TestTraceFetchClientsPG(t *testing.T) {
	de := newDeliveryEnv(t, false)
	ctx := de.txCtx()
	traceFixture(t, de, ctx)

	set, err := de.svc.TraceFetchClients(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("客户端汇总: %v", err)
	}
	find := func(rows []identitysvc.TraceFetchClient, key string) identitysvc.TraceFetchClient {
		for _, r := range rows {
			if r.Key == key {
				return r
			}
		}
		t.Fatalf("没有 %s：%+v", key, rows)
		return identitysvc.TraceFetchClient{}
	}
	clash := find(set.Families, "clash")
	if clash.Fetches < 5 || clash.Failures < 1 || clash.IPs < 2 || clash.Accounts < 2 {
		t.Fatalf("clash 行不对：%+v", clash)
	}
	if other := find(set.Families, "other"); other.Fetches < 1 || other.Failures < 1 {
		t.Fatalf("other 行不对：%+v", other)
	}
	ok := find(set.Results, string(FetchOK))
	if ok.Fetches < 4 || ok.Failures != 0 || ok.Accounts < 2 {
		t.Fatalf("ok 行不对：%+v", ok)
	}
	if e := find(set.Results, string(FetchError)); e.Fetches < 1 || e.Failures != e.Fetches {
		t.Fatalf("error 行的失败数应等于次数：%+v", e)
	}
	if retail := find(set.Kinds, "retail"); retail.Fetches < 5 {
		t.Fatalf("零售订阅应至少 5 次：%+v", retail)
	}
	for i := 1; i < len(set.Families); i++ {
		if set.Families[i].Fetches > set.Families[i-1].Fetches {
			t.Fatalf("家族应按次数降序：%+v", set.Families)
		}
	}
}
