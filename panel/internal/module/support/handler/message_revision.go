package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

func (h *Handler) editMessage(c *gin.Context) {
	ticketID, ok := pathID(c, "工单不存在")
	if !ok {
		return
	}
	messageID, err := uuid.Parse(c.Param("message_id"))
	if err != nil {
		httpx.Fail(c, service.ErrMessageNotFound)
		return
	}
	var req messageEditRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.EditMessage(c.Request.Context(), service.MessageMutationInput{
		TicketID: ticketID, MessageID: messageID, Body: req.Body, Version: req.Version, Reply: okReply,
	}); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, okResponse{OK: true})
}

func (h *Handler) withdrawMessage(c *gin.Context) {
	ticketID, ok := pathID(c, "工单不存在")
	if !ok {
		return
	}
	messageID, err := uuid.Parse(c.Param("message_id"))
	if err != nil {
		httpx.Fail(c, service.ErrMessageNotFound)
		return
	}
	var req messageWithdrawRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.WithdrawMessage(c.Request.Context(), service.MessageWithdrawInput{
		TicketID: ticketID, MessageID: messageID, Version: req.Version, Reply: okReply,
	}); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, okResponse{OK: true})
}
