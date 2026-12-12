package handler

// 入口链式组的后台接口：组、成员、服务器角色。

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type chainMemberResponse struct {
	ID                uuid.UUID          `json:"id"`
	Code              int                `json:"code"`
	LandingNodeID     *uuid.UUID         `json:"landing_node_id"`
	External          *chainExternalBody `json:"external"`
	LinkNodeID        *uuid.UUID         `json:"link_node_id"`
	LinkPort          *int               `json:"link_port"`
	Name              *string            `json:"name"`
	TrafficRateFactor float64            `json:"traffic_rate_factor"`
	Enabled           bool               `json:"enabled"`
	SortOrder         int                `json:"sort_order"`
	RouteGroupID      *uuid.UUID         `json:"route_group_id"`
	RouteRulesOff     []string           `json:"route_rules_off"`
	RowVersion        int64              `json:"row_version"`
}

type chainGroupResponse struct {
	ID           uuid.UUID             `json:"id"`
	Name         string                `json:"name"`
	EntryNodeID  uuid.UUID             `json:"entry_node_id"`
	LinkProtocol string                `json:"link_protocol"`
	Enabled      bool                  `json:"enabled"`
	RouteEnabled bool                  `json:"route_enabled"`
	RouteNote    string                `json:"route_note"`
	RouteExits   []routeExitResponse   `json:"route_exits"`
	RowVersion   int64                 `json:"row_version"`
	Members      []chainMemberResponse `json:"members"`
	CreatedAt    time.Time             `json:"created_at"`
	UpdatedAt    time.Time             `json:"updated_at"`
}

// routeExitResponse 是一个解锁出口的探测状态：state 为 ok / down / pending / unprobed。
type routeExitResponse struct {
	Tag   string     `json:"tag"`
	State string     `json:"state"`
	Since *time.Time `json:"since"`
	Error string     `json:"error"`
}

type chainGroupsResponse struct {
	Groups []chainGroupResponse `json:"groups"`
}

type chainGroupCreateRequest struct {
	Name         string    `json:"name"`
	EntryNodeID  uuid.UUID `json:"entry_node_id"`
	LinkProtocol string    `json:"link_protocol"`
	Enabled      *bool     `json:"enabled"`
}

type chainGroupPatchRequest struct {
	RowVersion   int64   `json:"row_version"`
	Name         *string `json:"name"`
	LinkProtocol *string `json:"link_protocol"`
	Enabled      *bool   `json:"enabled"`
	RouteEnabled *bool   `json:"route_enabled"`
}

// chainExternalBody 是外部落地的出站：类型与 settings（口径同节点出站）。
type chainExternalBody struct {
	Type     string          `json:"type"`
	Settings json.RawMessage `json:"settings"`
}

type chainMemberAddRequest struct {
	LandingNodeID     uuid.UUID          `json:"landing_node_id"`
	External          *chainExternalBody `json:"external"`
	Name              *string            `json:"name"`
	TrafficRateFactor *float64           `json:"traffic_rate_factor"`
	Enabled           *bool              `json:"enabled"`
}

type chainMemberPatchRequest struct {
	RowVersion        int64              `json:"row_version"`
	Name              nodeOptString      `json:"name"`
	TrafficRateFactor *float64           `json:"traffic_rate_factor"`
	Enabled           *bool              `json:"enabled"`
	RouteGroupID      nodeOptString      `json:"route_group_id"`
	RouteRulesOff     *[]string          `json:"route_rules_off"`
	External          *chainExternalBody `json:"external"`
}

type chainReorderRequest struct {
	MemberIDs []uuid.UUID `json:"member_ids"`
}

type serverRoleRequest struct {
	Role string `json:"role"`
}

func chainMemberFrom(m service.ChainMember) chainMemberResponse {
	var landing *uuid.UUID
	if m.LandingNodeID != uuid.Nil {
		id := m.LandingNodeID
		landing = &id
	}
	var ext *chainExternalBody
	if m.External != nil {
		ext = &chainExternalBody{Type: m.External.Type, Settings: m.External.Settings}
	}
	return chainMemberResponse{
		ID: m.ID, Code: m.Code, LandingNodeID: landing, External: ext, LinkNodeID: m.LinkNodeID, LinkPort: m.LinkPort,
		Name: m.Name, TrafficRateFactor: m.TrafficRateFactor.InexactFloat64(), Enabled: m.Enabled,
		SortOrder: m.SortOrder, RouteGroupID: m.RouteGroupID, RouteRulesOff: m.RouteRulesOff, RowVersion: m.RowVersion,
	}
}

func chainGroupFrom(g service.ChainGroup) chainGroupResponse {
	out := chainGroupResponse{
		ID: g.ID, Name: g.Name, EntryNodeID: g.EntryNodeID, LinkProtocol: g.LinkProtocol, Enabled: g.Enabled,
		RouteEnabled: g.RouteEnabled, RouteNote: g.RouteNote,
		RowVersion: g.RowVersion, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		Members:    make([]chainMemberResponse, len(g.Members)),
		RouteExits: make([]routeExitResponse, len(g.RouteExits)),
	}
	for i, e := range g.RouteExits {
		out.RouteExits[i] = routeExitResponse{Tag: e.Tag, State: e.State, Since: e.Since, Error: e.Error}
	}
	for i, m := range g.Members {
		out.Members[i] = chainMemberFrom(m)
	}
	return out
}

// chainRate 把请求里的倍率（数字）转成 decimal；没给返回 nil。
func chainRate(f *float64) *decimal.Decimal {
	if f == nil {
		return nil
	}
	d := decimal.NewFromFloat(*f)
	return &d
}

func (h *Handler) listChainGroups(c *gin.Context) {
	groups, err := h.svc.ListChainGroups(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]chainGroupResponse, len(groups))
	for i, g := range groups {
		out[i] = chainGroupFrom(g)
	}
	httpx.OK(c, chainGroupsResponse{Groups: out})
}

func (h *Handler) getChainGroup(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.GetChainGroup(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, chainGroupFrom(g))
}

func (h *Handler) createChainGroup(c *gin.Context) {
	var req chainGroupCreateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.CreateChainGroup(c.Request.Context(), service.ChainGroupInput{
		Name: req.Name, EntryNodeID: req.EntryNodeID, LinkProtocol: req.LinkProtocol, Enabled: req.Enabled,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, chainGroupFrom(g))
}

func (h *Handler) patchChainGroup(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req chainGroupPatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.PatchChainGroup(c.Request.Context(), id, service.ChainGroupPatch{
		RowVersion: req.RowVersion, Name: req.Name, LinkProtocol: req.LinkProtocol, Enabled: req.Enabled,
		RouteEnabled: req.RouteEnabled,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, chainGroupFrom(g))
}

func (h *Handler) deleteChainGroup(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req nodeRelayDeleteRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.DeleteChainGroup(c.Request.Context(), id, req.RowVersion); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeDeletedResponse{Deleted: true})
}

func (h *Handler) addChainMember(c *gin.Context) {
	gid, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req chainMemberAddRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	m, err := h.svc.AddChainMember(c.Request.Context(), gid, service.ChainMemberInput{
		LandingNodeID: req.LandingNodeID, External: chainExternalIn(req.External), Name: req.Name, TrafficRateFactor: chainRate(req.TrafficRateFactor), Enabled: req.Enabled,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, chainMemberFrom(m))
}

func (h *Handler) patchChainMember(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req chainMemberPatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	route, err := chainRouteGroupPatch(req.RouteGroupID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	m, err := h.svc.PatchChainMember(c.Request.Context(), id, service.ChainMemberPatch{
		RowVersion:        req.RowVersion,
		Name:              service.OptionalString{Set: req.Name.Set, Value: req.Name.Value},
		TrafficRateFactor: chainRate(req.TrafficRateFactor),
		Enabled:           req.Enabled,
		RouteGroup:        route,
		RouteRulesOff:     req.RouteRulesOff,
		External:          chainExternalIn(req.External),
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, chainMemberFrom(m))
}

func (h *Handler) removeChainMember(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req nodeRelayDeleteRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.RemoveChainMember(c.Request.Context(), id, req.RowVersion); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeDeletedResponse{Deleted: true})
}

func (h *Handler) reorderChainMembers(c *gin.Context) {
	gid, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req chainReorderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.ReorderChainMembers(c.Request.Context(), gid, req.MemberIDs); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.GetChainGroup(c.Request.Context(), gid)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, chainGroupFrom(g))
}

func (h *Handler) setServerRole(c *gin.Context) {
	id, err := inventoryPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req serverRoleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.Role == "" {
		httpx.Fail(c, errs.Invalid(map[string]string{"role": "必填"}))
		return
	}
	if err := h.svc.SetServerRole(c.Request.Context(), id, req.Role); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nodeOKResponse{OK: true})
}

// chainRouteGroupPatch 把请求里的 route_group_id（没给 / null / uuid 字符串）转成 service 的 OptionalUUID。
func chainRouteGroupPatch(o nodeOptString) (service.OptionalUUID, error) {
	if !o.Set || o.Value == nil || strings.TrimSpace(*o.Value) == "" {
		return service.OptionalUUID{Set: o.Set}, nil
	}
	id, err := uuid.Parse(strings.TrimSpace(*o.Value))
	if err != nil {
		return service.OptionalUUID{}, errs.Invalid(map[string]string{"route_group_id": "不是有效的路由组"})
	}
	return service.OptionalUUID{Set: true, Value: &id}, nil
}

// chainExternalIn 把请求里的外部落地转成 service 的输入；没给返回 nil。
func chainExternalIn(b *chainExternalBody) *service.ChainExternal {
	if b == nil {
		return nil
	}
	return &service.ChainExternal{Type: b.Type, Settings: b.Settings}
}
