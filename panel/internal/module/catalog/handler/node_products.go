package handler

// 独立节点商品的后台接口：上架、改价、下架（V-84 二期；2026-11-12 从 node 迁来，路径、JSON 与幂等作用域不变）。金额一律是分。
// 用户端的商品列表要看买家的套餐与持有情况，在 order 模块（GET /me/node-shop）。

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

type productPriceResponse struct {
	ID            string `json:"id"`
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	Amount        int64  `json:"amount"`
	Status        string `json:"status"`
}

type productResponse struct {
	PlanID           *uuid.UUID             `json:"plan_id"`
	ID               string                 `json:"id"`
	NodeID           string                 `json:"node_id"`
	NodeName         string                 `json:"node_name"`
	NodeLive         bool                   `json:"node_live"`
	Name             string                 `json:"name"`
	Description      string                 `json:"description"`
	Status           string                 `json:"status"`
	AllowNewPurchase bool                   `json:"allow_new_purchase"`
	AllowRenewal     bool                   `json:"allow_renewal"`
	SortOrder        int                    `json:"sort_order"`
	RowVersion       int64                  `json:"row_version"`
	TrafficBytes     *int64                 `json:"traffic_bytes"`
	CreatedAt        time.Time              `json:"created_at"`
	Prices           []productPriceResponse `json:"prices"`
}

type productListResponse struct {
	Products []productResponse `json:"products"`
}

type productPriceRequest struct {
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	Amount        int64  `json:"amount"`
}

type productCreateRequest struct {
	PlanID           string                `json:"plan_id"`
	NodeID           string                `json:"node_id"`
	Name             string                `json:"name"`
	Description      string                `json:"description"`
	AllowNewPurchase *bool                 `json:"allow_new_purchase"`
	AllowRenewal     *bool                 `json:"allow_renewal"`
	SortOrder        int                   `json:"sort_order"`
	Prices           []productPriceRequest `json:"prices"`
	TrafficBytes     *int64                `json:"traffic_bytes"`
}

type productPatchRequest struct {
	RowVersion       int64                  `json:"row_version"`
	Name             *string                `json:"name"`
	Description      *string                `json:"description"`
	AllowNewPurchase *bool                  `json:"allow_new_purchase"`
	AllowRenewal     *bool                  `json:"allow_renewal"`
	SortOrder        *int                   `json:"sort_order"`
	Prices           *[]productPriceRequest `json:"prices"`
	TrafficBytes     *int64                 `json:"traffic_bytes"`
}

type productArchiveRequest struct {
	RowVersion int64 `json:"row_version"`
}

func productPriceInputs(in []productPriceRequest) []service.NodePriceInput {
	out := make([]service.NodePriceInput, len(in))
	for i, p := range in {
		out[i] = service.NodePriceInput{Interval: p.Interval, IntervalCount: p.IntervalCount, Amount: money.FromCents(p.Amount)}
	}
	return out
}

func productFrom(p service.NodeProduct) (productResponse, error) {
	out := productResponse{
		ID: p.ID.String(), PlanID: p.PlanID, NodeID: p.NodeID.String(), NodeName: p.NodeName, NodeLive: p.NodeLive, Name: p.Name,
		Description: p.Description, Status: p.Status, AllowNewPurchase: p.AllowNew, AllowRenewal: p.AllowRenewal,
		SortOrder: p.SortOrder, RowVersion: p.RowVersion, TrafficBytes: p.TrafficBytes, CreatedAt: p.CreatedAt, Prices: make([]productPriceResponse, len(p.Prices)),
	}
	for i, pr := range p.Prices {
		cents, err := money.ToCents(pr.Amount)
		if err != nil {
			return productResponse{}, errs.Wrap(errs.Internal, err)
		}
		out.Prices[i] = productPriceResponse{ID: pr.ID.String(), Interval: pr.Interval, IntervalCount: pr.IntervalCount, Amount: cents, Status: pr.Status}
	}
	return out, nil
}

// productPathID 解析路径里的商品 id；格式不对按不存在回 404。
func productPathID(c *gin.Context) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return uuid.Nil, errs.New(errs.NotFound)
	}
	return id, nil
}

func (h *Handler) listProducts(c *gin.Context) {
	list, err := h.svc.ListNodeProducts(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := productListResponse{Products: make([]productResponse, 0, len(list))}
	for _, p := range list {
		r, err := productFrom(p)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		out.Products = append(out.Products, r)
	}
	httpx.OK(c, out)
}

func (h *Handler) createProduct(c *gin.Context) {
	var req productCreateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	// plan_id 可空：不挂套餐的商品，买家有任意生效的订阅套餐即可买
	planID := uuid.Nil
	if rawPlan := strings.TrimSpace(req.PlanID); rawPlan != "" {
		var err error
		if planID, err = uuid.Parse(rawPlan); err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"plan_id": "格式不正确"}))
			return
		}
	}
	nodeID, err := uuid.Parse(req.NodeID)
	if err != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"node_id": "请选一个节点"}))
		return
	}
	allowNew, allowRenew := true, true
	if req.AllowNewPurchase != nil {
		allowNew = *req.AllowNewPurchase
	}
	if req.AllowRenewal != nil {
		allowRenew = *req.AllowRenewal
	}
	p, err := h.svc.CreateNodeProduct(c.Request.Context(), service.NodeProductInput{
		PlanID: planID, NodeID: nodeID, Name: req.Name, Description: req.Description, AllowNew: allowNew, AllowRenewal: allowRenew,
		SortOrder: req.SortOrder, Prices: productPriceInputs(req.Prices), TrafficBytes: req.TrafficBytes,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := productFrom(p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, r)
}

func (h *Handler) patchProduct(c *gin.Context) {
	id, err := productPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req productPatchRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	patch := service.NodeProductPatch{
		RowVersion: req.RowVersion, Name: req.Name, Description: req.Description,
		AllowNew: req.AllowNewPurchase, AllowRenewal: req.AllowRenewal, SortOrder: req.SortOrder, TrafficBytes: req.TrafficBytes,
	}
	if req.Prices != nil {
		in := productPriceInputs(*req.Prices)
		patch.Prices = &in
	}
	p, err := h.svc.UpdateNodeProduct(c.Request.Context(), id, patch)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := productFrom(p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, r)
}

func (h *Handler) archiveProduct(c *gin.Context) {
	id, err := productPathID(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req productArchiveRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := h.svc.ArchiveNodeProduct(c.Request.Context(), id, req.RowVersion)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := productFrom(p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, r)
}

// registerNodeProducts 注册商品的后台路由：读要登录；上架、改、下架防重试（作用域名沿用 node_product_*）。
func (h *Handler) registerNodeProducts(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/node-products", k.RequireAuth, h.listProducts)
	v1.POST("/node-products", k.RequireAuth, k.Idempotency("node_product_create"), h.createProduct)
	v1.PATCH("/node-products/:id", k.RequireAuth, k.Idempotency("node_product_update"), h.patchProduct)
	v1.POST("/node-products/:id/archive", k.RequireAuth, k.Idempotency("node_product_archive"), h.archiveProduct)
}
