package handler

import (
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// userCommission 是后台用户详情的「邀请与佣金」：与用户端「我的佣金」同一份数据（汇总、佣金明细、提现、转余额），
// 只是按路径里的用户读。明细里第 1 级的下线邮箱照旧打码，第 2、3 级不给来源。只读，登录即可。
func (h *Handler) userCommission(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	mc, err := h.svc.MyCommission(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	resp, err := myCommissionFrom(mc)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.OK(c, resp)
}
