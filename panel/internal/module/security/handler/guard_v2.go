package handler

import (
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

func (h *Handler) registerGuardV2(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/guard/review-queue", k.RequireAuth, h.listReviewQueue)
	v1.POST("/guard/review-queue/:user_id/approve-watch", k.RequireAuth, k.Idempotency("guard_canary_approve"), h.approveWatch)
	v1.GET("/guard/canaries", k.RequireAuth, h.listCanaries)
	v1.POST("/guard/canaries/:binding_id/rollback", k.RequireAuth, k.Idempotency("guard_canary_rollback"), h.rollbackCanary)
	v1.GET("/guard/co-use/disconnects", k.RequireAuth, h.listCoUseDisconnects)
}

type canaryBindingDTO struct {
	BindingID        string     `json:"binding_id"`
	WatchGroupID     *int64     `json:"watch_group_id"`
	SubscriptionID   string     `json:"subscription_id"`
	UserID           string     `json:"user_id"`
	AccountID        string     `json:"account_id"`
	Email            string     `json:"email"`
	ApprovedBy       string     `json:"approved_by"`
	ApprovedAt       time.Time  `json:"approved_at"`
	Epoch            int        `json:"epoch"`
	BaitIP           string     `json:"bait_ip"`
	BaitPort         int        `json:"bait_port"`
	BaitHost         string     `json:"bait_host"`
	BaitSNI          string     `json:"bait_sni"`
	Status           string     `json:"status"`
	AssignedAt       time.Time  `json:"assigned_at"`
	FirstDeliveredAt *time.Time `json:"first_delivered_at"`
	LastDeliveredAt  *time.Time `json:"last_delivered_at"`
	DeliveredPulls   int        `json:"delivered_pulls"`
	SelfCheckHits    int        `json:"self_check_hits"`
	HostileHits      int        `json:"hostile_hits"`
	LastHostileAt    *time.Time `json:"last_hostile_at"`
	DecidedAt        *time.Time `json:"decided_at"`
	DecisionReason   string     `json:"decision_reason"`
	Retired          bool       `json:"retired"`
	RollbackBy       string     `json:"rollback_by"`
	RollbackReason   string     `json:"rollback_reason"`
	RolledBackAt     *time.Time `json:"rolled_back_at"`
}

func canaryToDTO(v service.CanaryBindingView) canaryBindingDTO {
	var gid *int64
	if v.WatchGroupID > 0 {
		g := v.WatchGroupID
		gid = &g
	}
	return canaryBindingDTO{
		BindingID:        v.BindingID,
		WatchGroupID:     gid,
		SubscriptionID:   v.SubscriptionID.String(),
		UserID:           v.UserID.String(),
		AccountID:        v.UserID.String(),
		Email:            v.Email,
		ApprovedBy:       v.ApprovedBy,
		ApprovedAt:       v.ApprovedAt,
		Epoch:            v.Epoch,
		BaitIP:           v.BaitIP,
		BaitPort:         v.BaitPort,
		BaitHost:         v.BaitHost,
		BaitSNI:          v.BaitSNI,
		Status:           v.Status,
		AssignedAt:       v.AssignedAt,
		FirstDeliveredAt: v.FirstDeliveredAt,
		LastDeliveredAt:  v.LastDeliveredAt,
		DeliveredPulls:   v.DeliveredPulls,
		SelfCheckHits:    v.SelfCheckHits,
		HostileHits:      v.HostileHits,
		LastHostileAt:    v.LastHostileAt,
		DecidedAt:        v.DecidedAt,
		DecisionReason:   v.DecisionReason,
		Retired:          v.Retired,
		RollbackBy:       v.RollbackBy,
		RollbackReason:   v.RollbackReason,
		RolledBackAt:     v.RolledBackAt,
	}
}

type reviewQueueItemDTO struct {
	UserID               uuid.UUID          `json:"user_id"`
	Email                string             `json:"email"`
	Verdict              string             `json:"verdict"`
	Score                int                `json:"score"`
	Rules                int                `json:"rules"`
	Strong               bool               `json:"strong"`
	Disposition          string             `json:"disposition"`
	PrimaryTrack         string             `json:"primary_track"`
	LeakScore            int                `json:"leak_score"`
	AbuseScore           int                `json:"abuse_score"`
	ResellScore          int                `json:"resell_score"`
	ManualReviewRequired bool               `json:"manual_review_required"`
	ArchiveOnlyNote      string             `json:"archive_only_note"`
	UpdatedAt            time.Time          `json:"updated_at"`
	V2Evidence           json.RawMessage    `json:"v2_evidence,omitempty"`
	Canary               *canaryBindingDTO  `json:"canary,omitempty"`
	Canaries             []canaryBindingDTO `json:"canaries"`
}

type reviewQueueResponse struct {
	Items []reviewQueueItemDTO `json:"items"`
	Total int64                `json:"total"`
}

func (h *Handler) listReviewQueue(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.behavior().ListReviewQueue(c.Request.Context(), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]reviewQueueItemDTO, 0, len(rows))
	for _, r := range rows {
		cbs := make([]canaryBindingDTO, 0, len(r.Canaries))
		for _, cb := range r.Canaries {
			cbs = append(cbs, canaryToDTO(cb))
		}
		var active *canaryBindingDTO
		if r.ActiveCanary != nil {
			d := canaryToDTO(*r.ActiveCanary)
			active = &d
		}
		out = append(out, reviewQueueItemDTO{
			UserID:               r.UserID,
			Email:                r.Email,
			Verdict:              r.Verdict,
			Score:                r.Score,
			Rules:                r.Rules,
			Strong:               r.Strong,
			Disposition:          r.Disposition,
			PrimaryTrack:         r.PrimaryTrack,
			LeakScore:            r.LeakScore,
			AbuseScore:           r.AbuseScore,
			ResellScore:          r.ResellScore,
			ManualReviewRequired: r.ManualReviewRequired,
			ArchiveOnlyNote:      r.ArchiveOnlyNote,
			UpdatedAt:            r.UpdatedAt,
			V2Evidence:           r.V2Evidence,
			Canary:               active,
			Canaries:             cbs,
		})
	}
	httpx.OK(c, reviewQueueResponse{Items: out, Total: total})
}

type approveWatchRequest struct {
	WatchGroupID   *int64     `json:"watch_group_id"`
	SubscriptionID *uuid.UUID `json:"subscription_id"`
	Note           string     `json:"note"`
	Reason         string     `json:"reason"`
	HostZone       string     `json:"host_zone"`
	SNIZone        string     `json:"sni_zone"`
	BaitIPs        []string   `json:"bait_ips"`
}

func (h *Handler) approveWatch(c *gin.Context) {
	userID, ok := idParam(c, "user_id")
	if !ok {
		return
	}
	var req approveWatchRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	res, err := h.behavior().ApproveWatchGroup(c.Request.Context(), userID, service.ApproveWatchInput{
		WatchGroupID:   req.WatchGroupID,
		SubscriptionID: req.SubscriptionID,
		Note:           req.Note,
		Reason:         req.Reason,
		HostZone:       req.HostZone,
		SNIZone:        req.SNIZone,
		BaitIPs:        req.BaitIPs,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, canaryToDTO(res))
}

type canariesResponse struct {
	Canaries []canaryBindingDTO `json:"canaries"`
	Total    int64              `json:"total"`
}

func (h *Handler) listCanaries(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.behavior().ListCanaryBindings(c.Request.Context(), c.Query("status"), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]canaryBindingDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, canaryToDTO(r))
	}
	httpx.OK(c, canariesResponse{Canaries: out, Total: total})
}

type rollbackCanaryRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) rollbackCanary(c *gin.Context) {
	bindingID := c.Param("binding_id")
	var req rollbackCanaryRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.behavior().RollbackCanaryBinding(c.Request.Context(), bindingID, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, canaryToDTO(res))
}

type coUseDisconnectDTO struct {
	ID               uuid.UUID  `json:"id"`
	SubscriptionID   uuid.UUID  `json:"subscription_id"`
	UserID           uuid.UUID  `json:"user_id"`
	Email            string     `json:"email"`
	PeakDevices      int        `json:"peak_devices"`
	DeviceLimit      int        `json:"device_limit"`
	DisconnectedAt   time.Time  `json:"disconnected_at"`
	BlockedUntil     time.Time  `json:"blocked_until"`
	RestoredAt       *time.Time `json:"restored_at"`
	RestoreReason    string     `json:"restore_reason"`
	ThrottleApplied  bool       `json:"throttle_applied"`
	PrevThrottleKbps *int       `json:"prev_throttle_kbps"`
}

type coUseDisconnectsResponse struct {
	Disconnects []coUseDisconnectDTO `json:"disconnects"`
	Total       int64                `json:"total"`
}

func (h *Handler) listCoUseDisconnects(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	q := c.Query("active_only")
	activeOnly := q == "1" || q == "true" || c.Query("active") == "1"
	rows, total, err := h.behavior().ListCoUseDisconnects(c.Request.Context(), activeOnly, limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]coUseDisconnectDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, coUseDisconnectDTO(r))
	}
	httpx.OK(c, coUseDisconnectsResponse{Disconnects: out, Total: total})
}
