//go:build dev

package app

// 开发构建专用（-tags dev）：GET /__dev/preflight 的自检。每项回 ok / missing（必需、缺了就不能用）/ warn（可选），
// 缺的写明怎么补；整体 ok 只看必需项。密钥只报名字与有没有配，不报值。

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	migrations "github.com/aegispanel/aegis/db/migrations"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/redisx"
	"github.com/aegispanel/aegis/web"
)

const (
	devCheckOK      = "ok"
	devCheckMissing = "missing"
	devCheckWarn    = "warn"
)

type devCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Fix 是缺了怎么补（ok 时为空）
	Fix string `json:"fix,omitempty"`
}

type devPreflightResponse struct {
	OK     bool       `json:"ok"`
	Side   string     `json:"side"`
	Env    string     `json:"env"`
	Checks []devCheck `json:"checks"`
}

type devPreflight struct {
	r   *runtime
	svc *services
}

// devSeedFix 是种子账号缺了时的补法（与 .agents/skills/dev-server 的说法一致）。
const devSeedFix = "在仓库根跑 bash .agents/skills/dev-server/ensure-dev-server.sh（会迁移并灌种子），或在 panel/ 下 set -a && . dev/.env && set +a && ./bin/pandora-dev dev seed"

func (p *devPreflight) run(ctx context.Context, side string) devPreflightResponse {
	var checks []devCheck
	add := func(name, status, detail, fix string) {
		if status == devCheckOK {
			fix = ""
		}
		checks = append(checks, devCheck{Name: name, Status: status, Detail: detail, Fix: fix})
	}

	dbOK := true
	if err := p.r.db.Ping(ctx); err != nil {
		dbOK = false
		add("database", devCheckMissing, "连不上 PostgreSQL："+err.Error(),
			"起数据基座：在 panel/ 下 sudo docker compose -f dev/docker-compose.yml -f dev/docker-compose.orb.yml --env-file dev/.env up -d --wait（orb 外用 make up）")
	} else {
		add("database", devCheckOK, "PostgreSQL 连得上", "")
	}

	if dbOK {
		p.checkMigrations(ctx, add)
	} else {
		add("migrations", devCheckMissing, "库连不上，没法查迁移", "先修 database")
	}

	if err := redisx.Ping(ctx, p.r.redis); err != nil {
		add("redis", devCheckMissing, "连不上 Redis："+err.Error(), "起数据基座（同 database 的补法）")
	} else {
		add("redis", devCheckOK, "Redis 连得上", "")
	}

	if dbOK {
		p.checkSeed(ctx, add)
	} else {
		add("seed_accounts", devCheckMissing, "库连不上，没法查种子账号", "先修 database")
	}

	for _, app := range []struct {
		name string
		fsys fs.FS
	}{{"customer", web.CustomerApp}, {"admin", web.AdminApp}} {
		index, err := fs.ReadFile(app.fsys, "index.html")
		switch {
		case err != nil:
			add("frontend_embed_"+app.name, devCheckWarn, "读不到嵌入的 index.html："+err.Error(), "在 panel/ 下 make frontend-embed 后重新构建")
		case strings.Contains(string(index), `name="pandora-placeholder"`):
			add("frontend_embed_"+app.name, devCheckWarn,
				"二进制里嵌的是占位页：这个端口的 / 只有一行提示。看页面用 .amp/dev-ports.json 里的 "+app.name+"_web（vite，/v1 与 /__dev 代理到本面板）",
				"一般不用补。非要用面板自己的端口看页面：在 panel/ 下 make frontend-embed 后重新跑 ensure-dev-server.sh（会改动入库的 web/*/index.html，别提交）")
		default:
			add("frontend_embed_"+app.name, devCheckOK, "嵌入了真前端产物", "")
		}
	}

	cfg := p.r.cfg
	for _, s := range []struct {
		name string
		set  bool
	}{
		{"PANDORA_DATABASE_URL", cfg.Database.URL.Reveal() != ""},
		{"PANDORA_DATABASE_MIGRATION_URL", cfg.Database.MigrationURL.Reveal() != ""},
		{"PANDORA_REDIS_URL", cfg.Redis.URL.Reveal() != ""},
		{"PANDORA_SECRETS_MASTER_KEY", cfg.Secrets.MasterKey.Reveal() != ""},
		{"PANDORA_AUTH_PUBLIC_JWT_SECRET", cfg.Auth.PublicJWTSecret.Reveal() != ""},
		{"PANDORA_AUTH_ADMIN_JWT_SECRET", cfg.Auth.AdminJWTSecret.Reveal() != ""},
	} {
		if s.set {
			add("secret:"+s.name, devCheckOK, "已配置", "")
		} else {
			add("secret:"+s.name, devCheckMissing, "没配置", "写进 panel/dev/.env（orb 里 .agents/setup 会生成；值别贴进对话）")
		}
	}
	if cfg.GRPC.Node.PublicHost == "" {
		add("config:PANDORA_GRPC_NODE_PUBLIC_HOST", devCheckWarn, "没配置：节点 gRPC 不起，后台签安装令牌会报「节点通道未配置」",
			"要走加服务器流程时在 panel/dev/.env 加 PANDORA_GRPC_NODE_PUBLIC_HOST=127.0.0.1 再跑 ensure-dev-server.sh")
	} else {
		add("config:PANDORA_GRPC_NODE_PUBLIC_HOST", devCheckOK, "已配置", "")
	}

	ok := true
	for _, c := range checks {
		if c.Status == devCheckMissing {
			ok = false
		}
	}
	return devPreflightResponse{OK: ok, Side: side, Env: cfg.Env, Checks: checks}
}

func (p *devPreflight) checkMigrations(ctx context.Context, add func(name, status, detail, fix string)) {
	const fix = "在 panel/ 下 set -a && . dev/.env && set +a && ./bin/pandora-dev migrate up（ensure-dev-server.sh 会做）"
	sqlDB, err := p.r.db.Base().DB()
	if err != nil {
		add("migrations", devCheckMissing, "取不到连接："+err.Error(), fix)
		return
	}
	versions, err := migrations.Status(ctx, sqlDB)
	if err != nil {
		add("migrations", devCheckMissing, "读迁移状态失败："+err.Error(), fix)
		return
	}
	var pending []string
	for _, v := range versions {
		if !v.Applied {
			pending = append(pending, fmt.Sprintf("%05d", v.Version))
		}
	}
	if len(pending) > 0 {
		add("migrations", devCheckMissing, fmt.Sprintf("有 %d 个迁移没执行：%s", len(pending), strings.Join(pending, " ")), fix)
		return
	}
	add("migrations", devCheckOK, fmt.Sprintf("已到最新（%05d）", migrations.MaxVersion()), "")
}

func (p *devPreflight) checkSeed(ctx context.Context, add func(name, status, detail, fix string)) {
	for _, a := range devSeedAccounts {
		u, err := p.svc.identity.FindByEmail(ctx, a.Email)
		if err != nil {
			if errs.As(err).Code == errs.NotFound {
				add("seed_account:"+a.Email, devCheckMissing, "种子账号不存在（"+a.Role+"）", devSeedFix)
			} else {
				add("seed_account:"+a.Email, devCheckMissing, "查账号失败："+err.Error(), devSeedFix)
			}
			continue
		}
		staff, err := p.svc.auth.IsStaff(ctx, u.ID)
		switch {
		case err != nil:
			add("seed_account:"+a.Email, devCheckMissing, "查管理员名单失败："+err.Error(), devSeedFix)
		case u.Status != "active":
			add("seed_account:"+a.Email, devCheckMissing, "账号状态是 "+u.Status+"，登不进去", "后台把它改回 active，或重建开发库")
		case (a.Email == devSeedAdmin) != staff:
			add("seed_account:"+a.Email, devCheckMissing, fmt.Sprintf("管理员身份不对（is_admin=%v）", staff), "用 pandora-dev admin grant / revoke 改回来")
		default:
			add("seed_account:"+a.Email, devCheckOK, a.Role, "")
		}
	}
}
