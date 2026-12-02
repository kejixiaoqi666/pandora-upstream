package service

import (
	"context"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 运维请求（带对了运维令牌，httpx.OpsMark 打的标）：不计猜链接、不判、不计数、不进事件；同样的请求不带标照常拦。
func TestOpsRequestsBypassGuard(t *testing.T) {
	const src = "203.0.113.1"
	s := newTestService(ModeEnforce, 0, nil, rule(KindIP, ActionDeny, ScopeSite, "198.51.100.7"))
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubEnumLimit: 3}, []model.Rule{rule(KindIP, ActionDeny, ScopeSite, "198.51.100.7")}))
	ops := reqmeta.With(context.Background(), reqmeta.Meta{IP: src, Ops: true})

	// 带标连猜 20 个假链接：一个都不记、真链接照常放行
	for i := 0; i < 20; i++ {
		s.NoteDenied(ops, src, "fake-token-"+strconv.Itoa(i)+"-xxxxxxxx")
	}
	if got := s.enum.count(src, s.clock()); got != 0 {
		t.Fatalf("运维请求不该计猜链接，记了 %d 个", got)
	}
	if got := s.Check(ops, ScopeSubscription, src, "clash", "real-token-1"); got != DecisionPass {
		t.Fatalf("运维请求应放行：%s", got)
	}
	// 名单拦着的来源，带标也放行（我们自己的脚本不该被自己的名单挡住）
	if got := s.Check(ops, ScopeSite, "198.51.100.7", "curl", ""); got != DecisionPass {
		t.Fatalf("运维请求不看名单：%s", got)
	}
	s.mu.Lock()
	counted, events := len(s.counters), len(s.events)
	s.mu.Unlock()
	if counted != 0 || events != 0 {
		t.Fatalf("运维请求不进总览计数与事件：计数 %d 项、事件 %d 条", counted, events)
	}
	s.NoteProbe(ops, src, "curl/8", "/wp-login.php")
	s.pmu.Lock()
	probes := len(s.probes)
	s.pmu.Unlock()
	if probes != 0 {
		t.Fatalf("运维请求不记探测路径，记了 %d 条", probes)
	}

	// 同样的请求不带标（或带错的令牌，中间件不打标，等同这里）：猜满 3 个就拦，名单照拦
	user := reqmeta.With(context.Background(), reqmeta.Meta{IP: src})
	for i := 0; i < 3; i++ {
		s.NoteDenied(user, src, "fake-token-"+strconv.Itoa(i)+"-xxxxxxxx")
	}
	if got := s.Check(user, ScopeSubscription, src, "clash", "real-token-1"); got != DecisionBlock {
		t.Fatalf("不带标猜满 3 个应拦：%s", got)
	}
	if got := s.Check(user, ScopeSite, "198.51.100.7", "curl", ""); got != DecisionBlock {
		t.Fatalf("不带标名单照拦：%s", got)
	}
}

// 运维登录不记登录来源（不然境外注册、入口规则会把我们自己的服务器算成用户的来源）。
func TestOpsLoginNotRecordedAsAccountSource(t *testing.T) {
	s := newTestService(ModeMonitor, 0, nil)
	s.UseIPClass(fakeClass{cl: ipintel.Class{ASN: 15169, Country: "US"}})
	ctx := reqmeta.With(context.Background(), reqmeta.Meta{IP: "8.8.8.8", Ops: true})
	s.NoteAccountSource(ctx, uuid.New(), false)
	s.lmu.Lock()
	n := len(s.lsrc)
	s.lmu.Unlock()
	if n != 0 {
		t.Fatalf("运维登录不该记来源，记了 %d 条", n)
	}
}
