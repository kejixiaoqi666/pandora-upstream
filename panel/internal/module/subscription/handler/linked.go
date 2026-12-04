package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// linkedSubscriptionDTO 是挂靠账号在「我的订阅」里只读看到的那份分销订阅（分销商替他开的）。
type linkedSubscriptionDTO struct {
	ID            string  `json:"id"`
	PlanName      string  `json:"plan_name"`
	State         string  `json:"state"`
	PeriodEnd     *string `json:"period_end"`
	Link          string  `json:"link"`
	LastFetchedAt *string `json:"last_fetched_at"`
	TrafficLimit  *int64  `json:"traffic_limit"`
	TrafficUsed   int64   `json:"traffic_used"`
}

// linkedSubscriptionResponse 是 GET /me/linked-subscription 的响应：不是挂靠账号时 subscription 为 null。
type linkedSubscriptionResponse struct {
	Subscription *linkedSubscriptionDTO `json:"subscription"`
}

// myLinkedSubscription 是 GET /me/linked-subscription：不是挂靠账号回 {"subscription": null}。
func (h *Handler) myLinkedSubscription(c *gin.Context) {
	it, ok, err := h.svc.MyLinkedSubscription(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !ok {
		httpx.OK(c, linkedSubscriptionResponse{})
		return
	}
	out := linkedSubscriptionDTO{
		ID: it.ID.String(), PlanName: it.PlanName, State: it.State, Link: it.Link,
		TrafficLimit: it.TrafficLimit, TrafficUsed: it.TrafficUsed,
	}
	if !it.Permanent && it.State != "pending" {
		v := it.PeriodEnd.UTC().Format(time.RFC3339)
		out.PeriodEnd = &v
	}
	if it.LastFetchedAt != nil {
		v := it.LastFetchedAt.UTC().Format(time.RFC3339)
		out.LastFetchedAt = &v
	}
	httpx.OK(c, linkedSubscriptionResponse{Subscription: &out})
}
