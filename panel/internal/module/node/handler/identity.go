package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

func (h *Handler) issueServerBootstrapToken(c *gin.Context) {
	id, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req bootstrapTokenRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	ctx := c.Request.Context()
	out, err := h.svc.IssueBootstrapToken(ctx, id, req.TTLMinutes, req.Join)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, bootstrapTokenResponseFrom(out))
}

func (h *Handler) nodeIdentity(c *gin.Context) {
	nodeID, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	v, err := h.svc.NodeIdentity(ctx, nodeID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeIdentityResponseFrom(v))
}

func (h *Handler) revokeNodeIdentity(c *gin.Context) {
	nodeID, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	if err := h.svc.RevokeNodeIdentity(ctx, nodeID); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, identityOKResponse{OK: true})
}

func (h *Handler) serverInstances(c *gin.Context) {
	id, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	list, err := h.svc.ServerInstances(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, instancesResponseFrom(list))
}

func (h *Handler) revokeServerInstance(c *gin.Context) {
	id, err := poolPathID(c, "id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	instID, err := poolPathID(c, "instance_id")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.RevokeInstance(c.Request.Context(), id, instID); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, identityOKResponse{OK: true})
}

// rotateServerProxyIdentities 是 POST /v1/servers/rotate-proxy-identities：节点机泄露了名单时，
// 给可能出现在这些服务器名单上的订阅（含过期、流量用完的）换代理身份（订阅链接不变）。先 dry_run 看人数再真换。
func (h *Handler) rotateServerProxyIdentities(c *gin.Context) {
	var req proxyRotationRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(req.ServerIDs))
	for _, raw := range req.ServerIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"server_ids": "服务器 ID 格式不正确"}))
			return
		}
		ids = append(ids, id)
	}
	r, err := h.svc.RotateServerProxyIdentities(c.Request.Context(), ids, req.DryRun, req.GraceHours)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, proxyRotationResponse{DryRun: req.DryRun, GraceHours: r.GraceHours, Nodes: r.Nodes, Subscriptions: r.Subscriptions, Users: r.Users, OnRoster: r.OnRoster, Rotated: r.Rotated})
}
