//go:build dev

package app

// 开发构建专用（-tags dev，正式构建与发布包里没有这个文件，dev_off.go 是空实现）：两个引擎的根下挂 /__dev，
// 给本机与 orb 里的 agent 用（.agents/skills/dev-server）。运行时再加一道：只认 env=development，别的环境不挂并记一条警告。
//   GET /__dev                 列出可用的接口与种子账号
//   GET /__dev/login[/:email]  以种子账号（或给的邮箱）一键登录这一端，走真实的会话（auth 的 DevLogin），?to= 指定登录后去哪
//   GET /__dev/preflight       自检报告（JSON）：缺什么、怎么补；密钥只报名字

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	authh "github.com/aegispanel/aegis/internal/module/auth/handler"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type devEndpoint struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description"`
}

type devAccount struct {
	Email    string `json:"email"`
	Role     string `json:"role"`
	Password string `json:"password"`
}

type devIndexResponse struct {
	Side      string        `json:"side"`
	Endpoints []devEndpoint `json:"endpoints"`
	Accounts  []devAccount  `json:"accounts"`
}

// mountDev 在 env=development 时给两个引擎挂 /__dev。
func mountDev(r *runtime, svc *services, pub, adm *gin.Engine) {
	if r.cfg.Env != config.EnvDevelopment {
		r.log.Warn("这是开发构建（-tags dev），但 env 不是 development：不挂 /__dev", zap.String("env", r.cfg.Env))
		return
	}
	r.log.Warn("开发构建：已挂 /__dev（一键登录、自检），只能用在本机与 orb，不能部署")
	accounts := make([]devAccount, 0, len(devSeedAccounts))
	for _, a := range devSeedAccounts {
		accounts = append(accounts, devAccount{Email: a.Email, Role: a.Role, Password: devSeedPassword})
	}
	pre := &devPreflight{r: r, svc: svc}
	for _, side := range []struct {
		eng          *gin.Engine
		aud, name    string
		defaultEmail string
	}{
		{pub, authn.AudiencePublic, "customer", devSeedUser},
		{adm, authn.AudienceAdmin, "admin", devSeedAdmin},
	} {
		index := devIndexResponse{Side: side.name, Accounts: accounts, Endpoints: []devEndpoint{
			{"GET", "/__dev", "本页"},
			{"GET", "/__dev/login", "以 " + side.defaultEmail + " 登录这一端，跳到 /（?to=/#/... 指定去处）"},
			{"GET", "/__dev/login/:email", "以给的邮箱登录这一端（账号要已存在；后台只收管理员，用户端不收管理员）"},
			{"GET", "/__dev/preflight", "自检报告：库、迁移、Redis、种子账号、前端产物、必需的密钥（只报名字）"},
		}}
		login := authh.DevLogin(svc.auth, authOptions(r.cfg), side.aud, side.defaultEmail)
		g := side.eng.Group("/__dev")
		g.GET("", func(c *gin.Context) { httpx.OK(c, index) })
		g.GET("/login", login)
		g.GET("/login/:email", login)
		g.GET("/preflight", func(c *gin.Context) {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			defer cancel()
			httpx.OK(c, pre.run(ctx, side.name))
		})
	}
}
