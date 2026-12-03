package handler

import (
	"context"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// WatchGroupService 是观察组用到的 service 方法。
type WatchGroupService interface {
	WatchEnabled() bool
	ListWatchGroups(ctx context.Context, includeClosed bool) ([]service.WatchGroupView, error)
	CreateWatchGroup(ctx context.Context, in service.WatchGroupInput) (service.WatchGroupView, error)
	UpdateWatchGroup(ctx context.Context, id int64, in service.WatchGroupInput) error
	CloseWatchGroup(ctx context.Context, id int64) error
	SetWatchBaits(ctx context.Context, id int64, in []service.WatchBaitInput) error
	PreviewWatchWindow(ctx context.Context, from, to time.Time) (service.WatchPreview, error)
	AddWatchMembers(ctx context.Context, groupID int64, in service.WatchMembersInput) (service.WatchJoinResult, error)
	SplitWatchWindow(ctx context.Context, in service.WatchSplitInput) (service.WatchSplitResult, error)
	ListWatchMembers(ctx context.Context, groupID int64) ([]service.WatchMemberView, error)
	ReleaseWatchMembers(ctx context.Context, subIDs []uuid.UUID, reason string) (int, error)
	PromoteWatchMembers(ctx context.Context, subIDs []uuid.UUID, reason string) (service.WatchPromoteResult, error)
}

// 观察组：建组、配诱饵、入组、放回、升内鬼组都改变下发内容，写操作全挂幂等；读只要登录。
func (h *Handler) registerWatchGroups(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/guard/watch-groups", k.RequireAuth, h.listWatchGroups)
	v1.POST("/guard/watch-groups", k.RequireAuth, k.Idempotency("guard_watch_group_create"), h.createWatchGroup)
	v1.POST("/guard/watch-groups/split", k.RequireAuth, k.Idempotency("guard_watch_group_split"), h.splitWatchWindow)
	v1.PUT("/guard/watch-groups/:id", k.RequireAuth, k.Idempotency("guard_watch_group_update"), h.updateWatchGroup)
	v1.POST("/guard/watch-groups/:id/close", k.RequireAuth, k.Idempotency("guard_watch_group_close"), h.closeWatchGroup)
	v1.PUT("/guard/watch-groups/:id/baits", k.RequireAuth, k.Idempotency("guard_watch_group_baits"), h.setWatchBaits)
	v1.GET("/guard/watch-groups/:id/members", k.RequireAuth, h.listWatchMembers)
	v1.POST("/guard/watch-groups/:id/members", k.RequireAuth, k.Idempotency("guard_watch_member_add"), h.addWatchMembers)
	v1.GET("/guard/watch-window", k.RequireAuth, h.previewWatchWindow)
	v1.POST("/guard/watch-members/release", k.RequireAuth, k.Idempotency("guard_watch_member_release"), h.releaseWatchMembers)
	v1.POST("/guard/watch-members/promote", k.RequireAuth, k.Idempotency("guard_watch_member_promote"), h.promoteWatchMembers)
}

type watchBaitDTO struct {
	RealHost string `json:"real_host"`
	BaitHost string `json:"bait_host"`
	BaitPort int    `json:"bait_port"`
}

type watchGroupDTO struct {
	ID        int64          `json:"id"`
	Name      string         `json:"name"`
	Note      string         `json:"note"`
	Closed    bool           `json:"closed"`
	CreatedAt time.Time      `json:"created_at"`
	Members   int            `json:"members"`
	Baits     []watchBaitDTO `json:"baits"`
}

func watchGroupOut(g service.WatchGroupView) watchGroupDTO {
	out := watchGroupDTO{ID: g.ID, Name: g.Name, Note: g.Note, Closed: g.Closed, CreatedAt: g.CreatedAt, Members: g.Members, Baits: make([]watchBaitDTO, 0, len(g.Baits))}
	for _, b := range g.Baits {
		out.Baits = append(out.Baits, watchBaitDTO(b))
	}
	return out
}

type watchGroupsResponse struct {
	Enabled bool            `json:"enabled"`
	Groups  []watchGroupDTO `json:"groups"`
}

// listWatchGroups 列出观察组；?closed=1 连关掉的一起列。
func (h *Handler) listWatchGroups(c *gin.Context) {
	rows, err := h.svc.ListWatchGroups(c.Request.Context(), c.Query("closed") == "1")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := watchGroupsResponse{Enabled: h.svc.WatchEnabled(), Groups: make([]watchGroupDTO, 0, len(rows))}
	for _, g := range rows {
		out.Groups = append(out.Groups, watchGroupOut(g))
	}
	httpx.OK(c, out)
}

type watchGroupRequest struct {
	Name string `json:"name"`
	Note string `json:"note"`
}

func (h *Handler) createWatchGroup(c *gin.Context) {
	var req watchGroupRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.CreateWatchGroup(c.Request.Context(), service.WatchGroupInput(req))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, watchGroupOut(g))
}

// watchGroupID 读路径里的组 id；不是正整数按找不到。
func watchGroupID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(c, errs.New(errs.NotFound))
		return 0, false
	}
	return id, true
}

func (h *Handler) updateWatchGroup(c *gin.Context) {
	id, ok := watchGroupID(c)
	if !ok {
		return
	}
	var req watchGroupRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.UpdateWatchGroup(c.Request.Context(), id, service.WatchGroupInput(req)); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) closeWatchGroup(c *gin.Context) {
	id, ok := watchGroupID(c)
	if !ok {
		return
	}
	if err := h.svc.CloseWatchGroup(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type watchBaitsRequest struct {
	Baits []watchBaitDTO `json:"baits"`
}

// setWatchBaits 整组替换诱饵配置；空列表表示清空。
func (h *Handler) setWatchBaits(c *gin.Context) {
	id, ok := watchGroupID(c)
	if !ok {
		return
	}
	var req watchBaitsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in := make([]service.WatchBaitInput, 0, len(req.Baits))
	for _, b := range req.Baits {
		in = append(in, service.WatchBaitInput(b))
	}
	if err := h.svc.SetWatchBaits(c.Request.Context(), id, in); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type watchCandidateDTO struct {
	SubscriptionID uuid.UUID `json:"subscription_id"`
	UserID         uuid.UUID `json:"user_id"`
	UID            int64     `json:"uid"`
	Email          string    `json:"email"`
	Reseller       bool      `json:"reseller"`
	Insider        bool      `json:"insider"`
	Pulls          int       `json:"pulls"`
	IPs            int       `json:"ips"`
	FirstAt        time.Time `json:"first_at"`
	LastAt         time.Time `json:"last_at"`
	GroupID        int64     `json:"group_id"`
	GroupName      string    `json:"group_name"`
}

type watchPreviewResponse struct {
	Rows      []watchCandidateDTO `json:"rows"`
	Truncated bool                `json:"truncated"`
}

// watchWindowParams 读时间窗参数（RFC3339）。
func watchWindowParams(from, to string) (time.Time, time.Time, error) {
	f, err1 := time.Parse(time.RFC3339, from)
	t, err2 := time.Parse(time.RFC3339, to)
	if err1 != nil || err2 != nil {
		return time.Time{}, time.Time{}, errs.Invalid(map[string]string{"from": "时间格式不对"})
	}
	return f, t, nil
}

// previewWatchWindow 列出 ?from=&to= 窗口内成功拉过订阅的订阅（换域名之后到再次被墙之间）。
func (h *Handler) previewWatchWindow(c *gin.Context) {
	from, to, err := watchWindowParams(c.Query("from"), c.Query("to"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := h.svc.PreviewWatchWindow(c.Request.Context(), from, to)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := watchPreviewResponse{Truncated: p.Truncated, Rows: make([]watchCandidateDTO, 0, len(p.Rows))}
	for _, r := range p.Rows {
		out.Rows = append(out.Rows, watchCandidateDTO{
			SubscriptionID: r.SubscriptionID, UserID: r.UserID, UID: r.UID, Email: r.Email, Reseller: r.Reseller, Insider: r.Insider,
			Pulls: r.Pulls, IPs: r.IPs, FirstAt: r.FirstAt, LastAt: r.LastAt, GroupID: r.GroupID, GroupName: r.GroupName,
		})
	}
	httpx.OK(c, out)
}

type watchMembersRequest struct {
	SubscriptionIDs []uuid.UUID `json:"subscription_ids"`
	UIDs            []int64     `json:"uids"`
	Reason          string      `json:"reason"`
}

type watchJoinResponse struct {
	Joined         int     `json:"joined"`
	Moved          int     `json:"moved"`
	Unchanged      int     `json:"unchanged"`
	SkippedInsider int     `json:"skipped_insider"`
	NotFound       []int64 `json:"not_found"`
}

func (h *Handler) addWatchMembers(c *gin.Context) {
	id, ok := watchGroupID(c)
	if !ok {
		return
	}
	var req watchMembersRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.AddWatchMembers(c.Request.Context(), id, service.WatchMembersInput(req))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	nf := res.NotFound
	if nf == nil {
		nf = []int64{}
	}
	httpx.OK(c, watchJoinResponse{Joined: res.Joined, Moved: res.Moved, Unchanged: res.Unchanged, SkippedInsider: res.SkippedInsider, NotFound: nf})
}

type watchSplitRequest struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Groups     int    `json:"groups"`
	NamePrefix string `json:"name_prefix"`
	Reason     string `json:"reason"`
}

type watchSplitResponse struct {
	Groups         []watchGroupDTO `json:"groups"`
	SkippedInsider int             `json:"skipped_insider"`
}

// splitWatchWindow 把窗口内拉过订阅的订阅随机均分进 N 个新观察组。
func (h *Handler) splitWatchWindow(c *gin.Context) {
	var req watchSplitRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	from, to, err := watchWindowParams(req.From, req.To)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.SplitWatchWindow(c.Request.Context(), service.WatchSplitInput{From: from, To: to, Groups: req.Groups, NamePrefix: req.NamePrefix, Reason: req.Reason})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := watchSplitResponse{SkippedInsider: res.SkippedInsider, Groups: make([]watchGroupDTO, 0, len(res.Groups))}
	for _, g := range res.Groups {
		out.Groups = append(out.Groups, watchGroupOut(g))
	}
	httpx.Created(c, out)
}

type watchMemberDTO struct {
	SubscriptionID uuid.UUID `json:"subscription_id"`
	UserID         uuid.UUID `json:"user_id"`
	UID            int64     `json:"uid"`
	Email          string    `json:"email"`
	Reseller       bool      `json:"reseller"`
	Insider        bool      `json:"insider"`
	Reason         string    `json:"reason"`
	JoinedAt       time.Time `json:"joined_at"`
}

type watchMembersResponse struct {
	Members []watchMemberDTO `json:"members"`
}

func (h *Handler) listWatchMembers(c *gin.Context) {
	id, ok := watchGroupID(c)
	if !ok {
		return
	}
	rows, err := h.svc.ListWatchMembers(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := watchMembersResponse{Members: make([]watchMemberDTO, 0, len(rows))}
	for _, r := range rows {
		out.Members = append(out.Members, watchMemberDTO(r))
	}
	httpx.OK(c, out)
}

type watchSubsRequest struct {
	SubscriptionIDs []uuid.UUID `json:"subscription_ids"`
	Reason          string      `json:"reason"`
}

type watchReleaseResponse struct {
	Released int `json:"released"`
}

// releaseWatchMembers 放回：移出观察组，下次拉取拿回真地址。
func (h *Handler) releaseWatchMembers(c *gin.Context) {
	var req watchSubsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	n, err := h.svc.ReleaseWatchMembers(c.Request.Context(), req.SubscriptionIDs, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, watchReleaseResponse{Released: n})
}

type watchPromoteResponse struct {
	Accounts int `json:"accounts"`
	Released int `json:"released"`
}

// promoteWatchMembers 把订阅的属主账号升进内鬼组（确定是内鬼），并移出观察组。
func (h *Handler) promoteWatchMembers(c *gin.Context) {
	var req watchSubsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.PromoteWatchMembers(c.Request.Context(), req.SubscriptionIDs, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, watchPromoteResponse(res))
}
