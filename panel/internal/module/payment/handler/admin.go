package handler

import (
	"github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// listProviders 列出后台支付渠道卡片。
func (h *Handler) listProviders(c *gin.Context) {
	list := h.svc.ListProviders
	if c.Query("deleted") == "1" {
		list = h.svc.DeletedProviders
	}
	rows, err := list(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	providers := make([]providerResponse, 0, len(rows))
	for _, row := range rows {
		p, err := providerFrom(row)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		providers = append(providers, p)
	}
	httpx.OK(c, listProvidersResponse{Providers: providers})
}

// toggleProvider 启停渠道与是否接受新单。
func (h *Handler) toggleProvider(c *gin.Context) {
	var req toggleProviderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.ToggleProvider(c.Request.Context(), c.Param("code"), req.Enabled, req.AcceptingNew); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toggleProviderResponse{OK: true})
}

func (h *Handler) setProviderRoutingRole(c *gin.Context) {
	var req routingRoleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetProviderRoutingRole(c.Request.Context(), c.Param("code"), req.RoutingRole); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// createProvider 新建支付渠道。
func (h *Handler) createProvider(c *gin.Context) {
	var req createProviderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	settings, err := req.settings()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.CreateProvider(c.Request.Context(), service.CreateProviderInput{
		Code: req.Code, Adapter: req.Adapter, ProviderSettings: settings,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, providerWriteFrom(res))
}

// testProvider 测试渠道连通：请求体 {} 用已保存的配置，{"settings": {...}} 用表单里还没保存的值（形状同 PUT）。
func (h *Handler) testProvider(c *gin.Context) {
	var req testProviderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	var in *service.ProviderSettings
	if req.Settings != nil {
		s, err := req.Settings.settings()
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		in = &s
	}
	res, err := h.svc.TestProvider(c.Request.Context(), c.Param("code"), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, testProviderResponse{
		OK: res.OK, LatencyMS: res.Latency.Milliseconds(), GatewayMessage: res.GatewayMessage, Reason: res.Reason,
	})
}

// updateProvider 编辑支付渠道配置。
func (h *Handler) updateProvider(c *gin.Context) {
	var req providerSettingsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	settings, err := req.settings()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.UpdateProvider(c.Request.Context(), c.Param("code"), settings)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, providerWriteFrom(res))
}

// listLatePayments 分页列出挂账案。
func (h *Handler) listLatePayments(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 25, 100)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	list, err := h.svc.ListLatePayments(c.Request.Context(), c.Query("status"), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	cases := make([]lateCaseResponse, 0, len(list.Cases))
	for _, row := range list.Cases {
		lc, err := lateCaseFrom(row)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		cases = append(cases, lc)
	}
	pending, err := money.ToCents(list.Pending)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, listLatePaymentsResponse{
		Cases: cases, Total: list.Total, PendingAmount: pending,
	})
}

// applyLatePayment 将挂账金额转入用户余额。
func (h *Handler) applyLatePayment(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req applyLatePaymentRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	txnID, err := h.svc.ApplyLatePayment(c.Request.Context(), id, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, applyLatePaymentResponse{LedgerTxnID: txnID.String()})
}

// getPaymentSettings 读取支付回调地址前缀设置。
func (h *Handler) getPaymentSettings(c *gin.Context) {
	st, err := h.svc.PaymentSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, paymentSettingsResponse{
		NotifyBaseURL: st.NotifyBaseURL,
		EffectiveBase: st.EffectiveBase,
		SiteURL:       st.SiteURL,
	})
}

// putPaymentSettings 更新支付回调地址前缀。
func (h *Handler) putPaymentSettings(c *gin.Context) {
	var req paymentSettingsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetPaymentSettings(c.Request.Context(), req.NotifyBaseURL); err != nil {
		httpx.Fail(c, err)
		return
	}
	st, err := h.svc.PaymentSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, paymentSettingsResponse{
		NotifyBaseURL: st.NotifyBaseURL,
		EffectiveBase: st.EffectiveBase,
		SiteURL:       st.SiteURL,
	})
}

// reorderProviders 调整渠道显示顺序（收银台与后台列表同序）。
func (h *Handler) reorderProviders(c *gin.Context) {
	var req reorderProvidersRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.ReorderProviders(c.Request.Context(), req.Codes); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toggleProviderResponse{OK: true})
}

// markLateRefunded 把挂账案标记为渠道已原路退款：冲销挂账分录，不转入余额。
func (h *Handler) markLateRefunded(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req applyLatePaymentRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	txnID, err := h.svc.MarkLateRefunded(c.Request.Context(), id, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, applyLatePaymentResponse{LedgerTxnID: txnID.String()})
}

// deleteProvider 删除支付渠道：没用过的物理删除，用过的软删并停收新单（在途回调照常入账）；线下收款回 409。
func (h *Handler) deleteProvider(c *gin.Context) {
	mode, err := h.svc.DeleteProvider(c.Request.Context(), c.Param("code"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, providerDeletedResponse{Deleted: true, Mode: mode})
}

// providerDeletePreview 对应 GET /v1/payment-providers/:code/delete-preview：只读，不改任何数据。
func (h *Handler) providerDeletePreview(c *gin.Context) {
	p, err := h.svc.PreviewDeleteProvider(c.Request.Context(), c.Param("code"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, providerDeletePreviewResponse{
		Mode: p.Mode, Intents: p.Intents, PendingIntents: p.PendingIntents, Payments: p.Payments, Events: p.Events,
		Blocked: p.Blocked, Reason: p.Reason, Fix: p.Fix,
	})
}
