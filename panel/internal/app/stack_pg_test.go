package app

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/db"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// stack 是本机全栈：真 PG（testkit 的一次性库）、miniredis（业务与 asynq 都连它）、buildServices 装出的全部服务、
// 两个真引擎（用户端与后台，真路由与真中间件）。没有 worker 进程：队列里的任务不会被执行，要它的效果就直接调对应 service。
// 「真实路径」用例（money_paths_*、system_alert_*）用它，只看 HTTP 响应与库里的事实，不碰各模块内部实现。
type stack struct {
	t   *testing.T
	cfg *config.Config
	db  *db.DB
	mr  *miniredis.Miniredis
	svc *services
	pub *gin.Engine
	adm *gin.Engine
	// ops 是本机运维套接字上的引擎（ops_socket.go）
	ops *gin.Engine
}

func newStack(t *testing.T) *stack {
	t.Helper()
	d := testkit.DB(t)
	mr, rdb := testkit.Redis(t)
	cfg := testConfig(t)
	cfg.Redis.URL = config.Secret("redis://" + mr.Addr() + "/0")
	r := &runtime{cfg: cfg, log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	hub := realtime.NewHub(nil, nil, 100)
	pub, adm, ops := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))
	return &stack{t: t, cfg: cfg, db: d, mr: mr, svc: svc, pub: pub, adm: adm, ops: ops}
}
