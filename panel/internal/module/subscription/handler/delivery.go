package handler

import (
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// maxRevealReason 是后台复制订阅链接时选填原因的最多字数（与审计原因同上限）。
const maxRevealReason = 200

// mySubscriptionLinks 是用户端订阅链接列表。
func (h *Handler) mySubscriptionLinks(c *gin.Context) {
	links, err := h.svc.MyLinks(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toLinksResponse(links))
}

// rotateSubscriptionLink 是用户端换链接：旧链接立即失效，回新链接。
func (h *Handler) rotateSubscriptionLink(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	url, err := h.svc.MyRotate(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rotateLinkResponse{URL: url})
}

// openImport 是用户端开导入窗口（订阅导入限时）；没开限时回 mode=off。
func (h *Handler) openImport(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	w, err := h.svc.MyOpenImport(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toImportWindowResponse(w))
}

// mySubscriptionNodes 是用户端线路预览（只有名称、协议与倍率）。
func (h *Handler) mySubscriptionNodes(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	nodes, err := h.svc.MyNodes(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, toNodesResponse(nodes))
}

// mySubscriptionUsage 是用户端按日用量；days 不传时由 service 取缺省窗口。
func (h *Handler) mySubscriptionUsage(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	days := 0
	if raw := c.Query("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > service.MaxUsageDays {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "必须是 1 到 93 之间的整数"}))
			return
		}
		days = n
	}
	u, err := h.svc.MyUsage(c.Request.Context(), id, days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, toUsageResponse(u))
}

// adminRotateLink 是后台替用户换链接：原因选填（≤200 字，service 校验，进审计），回应里没有新链接。
func (h *Handler) adminRotateLink(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req adminRotateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	res, err := h.svc.AdminRotate(c.Request.Context(), id, reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, adminRotateResponse{OldRevoked: true, UserEmail: res.UserEmail})
}

// adminRevealLink 是后台查看用户订阅地址（二次开发）：原因可不填（2026-11-08 用户定；审计照写，没填记缺省说明）、响应禁缓存。
func (h *Handler) adminRevealLink(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req adminRotateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(reason) > maxRevealReason {
		httpx.Fail(c, errs.Invalid(map[string]string{"reason": "原因最多 200 个字"}))
		return
	}
	res, err := h.svc.AdminReveal(c.Request.Context(), id, reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, adminRevealResponse{UserEmail: res.UserEmail, URL: res.URL, ImportOpenUntil: utcPtr(res.ImportOpenUntil)})
}

// 用户端换链接的限频（用户 2026-10-07 定，按份）：每份两次之间至少 10 分钟、每份每天 5 次；另按账号每天 20 次兜底
// （每次换链接都触发节点名单重算）。5 与 20 是产品规则里的严格上限，用固定窗口计数（GCRA 一天里最多约 2n−1 次）。
// 被前面的维度拦下就不再检查后面的维度。后台替用户换不限频（有审计）。
var rotateRules = []struct {
	rule   ratelimit.Rule
	perSub bool
}{
	{ratelimit.Cooldown("sub_rotate_gap", 10*time.Minute), true},
	{ratelimit.FixedWindow("sub_rotate_day", 5, 24*time.Hour), true},
	{ratelimit.FixedWindow("sub_rotate_acct_day", 20, 24*time.Hour), false},
}

// rotateLimit 依次检查三条规则；超限回 429，文案写明还要等几分钟（N = RetryAfterSeconds 向上取整到分钟，至少 1）。
// 没有 Limiter（单测）或取不到登录主体时放行。
func (h *Handler) rotateLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.lim == nil {
			c.Next()
			return
		}
		p, ok := authn.FromGin(c)
		if !ok {
			c.Next()
			return
		}
		// 按份的键用规范化后的 id：uuid.Parse 认大写、带花括号、urn:uuid: 等写法，原样拼键就能换个写法绕过限频
		id, ok := subID(c)
		if !ok {
			c.Abort()
			return
		}
		user := p.UserID.String()
		for _, r := range rotateRules {
			key := user
			if r.perSub {
				key = user + ":" + id.String()
			}
			err := h.lim.Allow(c.Request.Context(), r.rule, key)
			if err == nil {
				continue
			}
			var e *errs.Error
			if errors.As(err, &e) && e.Code == errs.RateLimited {
				cp := *e
				mins := (cp.RetryAfterSeconds + 59) / 60
				if mins < 1 {
					mins = 1
				}
				cp.Message = "操作太频繁，请 " + strconv.Itoa(mins) + " 分钟后再试"
				httpx.Fail(c, &cp)
				return
			}
			httpx.Fail(c, err)
			return
		}
		c.Next()
	}
}

// adminTerminate 是后台终止一份订阅：原因必填（进审计）；用户账号不动，记录与账本保留。
func (h *Handler) adminTerminate(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req adminRotateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	res, err := h.svc.AdminTerminate(c.Request.Context(), id, reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, adminTerminateResponse{Terminated: true, UserEmail: res.UserEmail})
}
