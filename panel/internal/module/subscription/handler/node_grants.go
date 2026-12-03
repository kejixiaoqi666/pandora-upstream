package handler

// 独立节点授权的接口（2026-11-12 由 node 迁来，路径不变）：
// 后台把某个节点单独授权给某个用户（用户详情的「独立节点」页签、节点页的「谁拥有」）；
// 用户端「我的独立节点」：列出自己的独立节点（放在哪一份、到期日、状态），以及改放到另一份。

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// NodeGrantService 是独立节点授权用到的 service 方法。
type NodeGrantService interface {
	ListUserNodeGrants(ctx context.Context, userID uuid.UUID) ([]service.NodeGrant, error)
	ListNodeGrants(ctx context.Context, nodeID uuid.UUID) ([]service.NodeGrant, error)
	CreateNodeGrant(ctx context.Context, in service.NodeGrantInput) (service.NodeGrant, error)
	UpdateNodeGrant(ctx context.Context, id uuid.UUID, p service.NodeGrantPatch) (service.NodeGrant, error)
	RevokeNodeGrant(ctx context.Context, id uuid.UUID) error
	MyNodeGrants(ctx context.Context, userID uuid.UUID) ([]service.MyNodeGrant, error)
	BindMyNodeGrant(ctx context.Context, userID, grantID, subscriptionID uuid.UUID) error
}

type grantResponse struct {
	ID        string `json:"id"`
	NodeID    string `json:"node_id"`
	NodeName  string `json:"node_name"`
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	// SubscriptionID 是节点放在这个用户的哪一份；为空 = 还没放（不服务）
	SubscriptionID *string    `json:"subscription_id"`
	Source         string     `json:"source"`
	Status         string     `json:"status"`
	Effective      bool       `json:"effective"`
	ExpiresAt      *time.Time `json:"expires_at"`
	Note           string     `json:"note"`
	CreatedAt      time.Time  `json:"created_at"`
	RevokedAt      *time.Time `json:"revoked_at"`
	// Traffic 是本期流量；null = 不限额
	Traffic *grantTrafficResponse `json:"traffic"`
}

// grantTrafficResponse 是独立节点本期流量（字节），每月按购买时刻清零。
type grantTrafficResponse struct {
	Limit   int64     `json:"limit_bytes"`
	Used    int64     `json:"used_bytes"`
	ResetAt time.Time `json:"reset_at"`
}

func grantTrafficFrom(t *service.GrantTraffic) *grantTrafficResponse {
	if t == nil {
		return nil
	}
	return &grantTrafficResponse{Limit: t.Limit, Used: t.Used, ResetAt: t.ResetAt}
}

type grantListResponse struct {
	Grants []grantResponse `json:"grants"`
}

type grantCreateRequest struct {
	NodeID string `json:"node_id"`
	// ExpiresAt 是 RFC 3339 时间；不给表示长期有效
	ExpiresAt *string `json:"expires_at"`
	Note      string  `json:"note"`
	// SubscriptionID 选填：放进这个用户的哪一份；不给放他当前合格的那份
	SubscriptionID *string `json:"subscription_id"`
}

type grantPatchRequest struct {
	ExpiresAt   *string `json:"expires_at"`
	ClearExpiry bool    `json:"clear_expiry"`
	Note        *string `json:"note"`
	// SubscriptionID 非空是改放到这一份
	SubscriptionID *string `json:"subscription_id"`
}

type grantRevokeResponse struct {
	Deleted bool `json:"deleted"`
}

type myGrantResponse struct {
	ID       string `json:"id"`
	NodeName string `json:"node_name"`
	// SubscriptionID 是节点放在哪一份；为空 = 还没放进任何一份
	SubscriptionID *string `json:"subscription_id"`
	// State 是 active（在用）/ paused（放的那份不能用了，等改放）/ ended（已到期或已收回）
	State       string     `json:"state"`
	Source      string     `json:"source"`
	ExpiresAt   *time.Time `json:"expires_at"`
	CanRebind   bool       `json:"can_rebind"`
	BindTargets []string   `json:"bind_targets"`
	// Traffic 是本期流量；null = 不限额
	Traffic *grantTrafficResponse `json:"traffic"`
}

type myGrantListResponse struct {
	Grants []myGrantResponse `json:"grants"`
}

type myGrantBindRequest struct {
	SubscriptionID string `json:"subscription_id"`
}

func grantIDString(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func grantFrom(g service.NodeGrant) grantResponse {
	return grantResponse{
		ID: g.ID.String(), NodeID: g.NodeID.String(), NodeName: g.NodeName, UserID: g.UserID.String(), UserEmail: g.UserEmail,
		SubscriptionID: grantIDString(g.SubscriptionID), Source: g.Source, Status: g.Status, Effective: g.Effective, ExpiresAt: g.ExpiresAt, Note: g.Note,
		CreatedAt: g.CreatedAt, RevokedAt: g.RevokedAt, Traffic: grantTrafficFrom(g.Traffic),
	}
}

func grantListFrom(list []service.NodeGrant) grantListResponse {
	out := make([]grantResponse, len(list))
	for i, g := range list {
		out[i] = grantFrom(g)
	}
	return grantListResponse{Grants: out}
}

// parseGrantTime 解析 RFC 3339 时间；空串与 nil 都当没给。
func parseGrantTime(raw *string) (*time.Time, error) {
	if raw == nil || *raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *raw)
	if err != nil {
		return nil, errs.Invalid(map[string]string{"expires_at": "到期时间写成 2026-12-31T23:59:59+08:00 这样的格式"})
	}
	return &t, nil
}

// grantBindFrom 解析后台授权请求里选填的 subscription_id：空串与 nil 都当没给。
func grantBindFrom(raw *string) (*uuid.UUID, error) {
	if raw == nil || *raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(*raw)
	if err != nil || id == uuid.Nil {
		return nil, errs.Invalid(map[string]string{"subscription_id": "格式不正确"})
	}
	return &id, nil
}

// customerUserID 取用户端登录主体的用户 id；没有主体回 401。
func customerUserID(c *gin.Context) (uuid.UUID, bool) {
	p, ok := authn.From(c.Request.Context())
	if !ok || p.UserID == uuid.Nil {
		httpx.Fail(c, errs.New(errs.Unauthorized))
		return uuid.Nil, false
	}
	return p.UserID, true
}

func (h *Handler) listUserGrants(c *gin.Context) {
	userID, ok := subID(c)
	if !ok {
		return
	}
	list, err := h.svc.ListUserNodeGrants(c.Request.Context(), userID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, grantListFrom(list))
}

func (h *Handler) listNodeGrants(c *gin.Context) {
	nodeID, ok := subID(c)
	if !ok {
		return
	}
	list, err := h.svc.ListNodeGrants(c.Request.Context(), nodeID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, grantListFrom(list))
}

func (h *Handler) createUserGrant(c *gin.Context) {
	userID, ok := subID(c)
	if !ok {
		return
	}
	var req grantCreateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	nodeID, err := uuid.Parse(req.NodeID)
	if err != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"node_id": "请选一个节点"}))
		return
	}
	exp, err := parseGrantTime(req.ExpiresAt)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	sub, err := grantBindFrom(req.SubscriptionID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.CreateNodeGrant(c.Request.Context(), service.NodeGrantInput{NodeID: nodeID, UserID: userID, SubscriptionID: sub, ExpiresAt: exp, Note: req.Note})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, grantFrom(g))
}

func (h *Handler) patchGrant(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req grantPatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	exp, err := parseGrantTime(req.ExpiresAt)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	sub, err := grantBindFrom(req.SubscriptionID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.UpdateNodeGrant(c.Request.Context(), id, service.NodeGrantPatch{ExpiresAt: exp, ClearExpiry: req.ClearExpiry, Note: req.Note, SubscriptionID: sub})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, grantFrom(g))
}

func (h *Handler) revokeGrant(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	if err := h.svc.RevokeNodeGrant(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, grantRevokeResponse{Deleted: true})
}

func (h *Handler) myGrants(c *gin.Context) {
	userID, ok := customerUserID(c)
	if !ok {
		return
	}
	list, err := h.svc.MyNodeGrants(c.Request.Context(), userID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := myGrantListResponse{Grants: make([]myGrantResponse, len(list))}
	for i, g := range list {
		targets := make([]string, len(g.BindTargets))
		for j, id := range g.BindTargets {
			targets[j] = id.String()
		}
		out.Grants[i] = myGrantResponse{
			ID: g.ID.String(), NodeName: g.NodeName, SubscriptionID: grantIDString(g.SubscriptionID), State: g.State,
			Source: g.Source, ExpiresAt: g.ExpiresAt, CanRebind: g.CanRebind, BindTargets: targets,
			Traffic: grantTrafficFrom(g.Traffic),
		}
	}
	httpx.OK(c, out)
}

func (h *Handler) bindMyGrant(c *gin.Context) {
	userID, ok := customerUserID(c)
	if !ok {
		return
	}
	id, ok := subID(c)
	if !ok {
		return
	}
	var req myGrantBindRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	sub, err := uuid.Parse(req.SubscriptionID)
	if err != nil || sub == uuid.Nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"subscription_id": "请选一份套餐"}))
		return
	}
	if err := h.svc.BindMyNodeGrant(c.Request.Context(), userID, id, sub); err != nil {
		httpx.Fail(c, err)
		return
	}
	h.myGrants(c)
}

// registerPublicGrants 注册用户端「我的独立节点」：改放天然幂等（放到已在的那份不改），不挂幂等键。
func (h *Handler) registerPublicGrants(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/me/node-grants", k.RequireAuth, h.myGrants)
	v1.POST("/me/node-grants/:id/bind", k.RequireAuth, h.bindMyGrant)
}

// registerAdminGrants 注册独立节点授权的后台路由：授权与收回防重试，改不挂幂等。
func (h *Handler) registerAdminGrants(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/users/:id/node-grants", k.RequireAuth, h.listUserGrants)
	v1.POST("/users/:id/node-grants", k.RequireAuth, k.Idempotency("node_grant_create"), h.createUserGrant)
	v1.GET("/nodes/:id/grants", k.RequireAuth, h.listNodeGrants)
	v1.PATCH("/node-grants/:id", k.RequireAuth, h.patchGrant)
	v1.DELETE("/node-grants/:id", k.RequireAuth, k.Idempotency("node_grant_revoke"), h.revokeGrant)
}
