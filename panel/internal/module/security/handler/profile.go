package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 溯源抽屉：搜索（认 IP、邮箱、令牌哈希）与 IP / 账号画像。只读，登录即可。

// ProfileService 是这一侧用到的 service 方法；*service.Service 实现它。
type ProfileService interface {
	Search(ctx context.Context, q string) ([]service.SearchHit, error)
	IPProfileOf(ctx context.Context, ip string) (service.IPProfile, error)
	AccountProfileOf(ctx context.Context, userID uuid.UUID) (service.AccountProfile, error)
	TraceMark(ctx context.Context, text string) ([]service.MarkHit, error)
}

var _ ProfileService = (*service.Service)(nil)

func (h *Handler) registerProfile(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/guard/search", k.RequireAuth, h.search)
	v1.GET("/guard/profile/ip", k.RequireAuth, h.ipProfile)
	v1.GET("/guard/profile/account/:user_id", k.RequireAuth, h.accountProfile)
	v1.POST("/guard/trace-mark", k.RequireAuth, h.traceMark)
}

type searchHitDTO struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Label string `json:"label"`
}

type searchResponse struct {
	Hits []searchHitDTO `json:"hits"`
}

func (h *Handler) search(c *gin.Context) {
	hits, err := h.svc.Search(c.Request.Context(), c.Query("q"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]searchHitDTO, 0, len(hits))
	for _, x := range hits {
		out = append(out, searchHitDTO(x))
	}
	httpx.OK(c, searchResponse{Hits: out})
}

type netDTO struct {
	Kind       string `json:"kind"`
	Confidence string `json:"confidence"`
	ASN        uint32 `json:"asn"`
	ASName     string `json:"as_name"`
	Country    string `json:"country"`
	Domestic   bool   `json:"domestic"`
}

type countDTO struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

type dayCountDTO struct {
	Day string `json:"day"`
	N   int    `json:"n"`
}

type ipAccountDTO struct {
	UserID  uuid.UUID `json:"user_id"`
	Email   string    `json:"email"`
	Pulls   int       `json:"pulls"`
	Last    time.Time `json:"last"`
	Verdict string    `json:"verdict"`
}

// geoDTO 是来源 IP 的归属地，各项缺失为空串。
type geoDTO struct {
	Country string `json:"country"`
	Region  string `json:"region"`
	City    string `json:"city"`
	ISP     string `json:"isp"`
	Display string `json:"display"`
}

type gatewayHistoryRefDTO struct {
	SourceID  string     `json:"source_id"`
	RequestID *string    `json:"request_id"`
	Kind      string     `json:"kind"`
	At        time.Time  `json:"at"`
	UserID    *uuid.UUID `json:"user_id"`
	IP        string     `json:"ip"`
	Summary   string     `json:"summary"`
}

type ipProfileResponse struct {
	IP             string                 `json:"ip"`
	Net            netDTO                 `json:"net"`
	Pulls          int                    `json:"pulls"`
	Failures       int                    `json:"failures"`
	First          *time.Time             `json:"first"`
	Last           *time.Time             `json:"last"`
	Accounts       []ipAccountDTO         `json:"accounts"`
	Families       []countDTO             `json:"families"`
	Daily          []dayCountDTO          `json:"daily"`
	Events         []eventDTO             `json:"events"`
	Listed         string                 `json:"listed"`
	Owner          string                 `json:"owner"`
	Geo            geoDTO                 `json:"geo"`
	Node           *nodeIPDTO             `json:"node"`
	GatewayHistory []gatewayHistoryRefDTO `json:"gateway_history"`
}

func counts(in []service.Count) []countDTO {
	out := make([]countDTO, 0, len(in))
	for _, x := range in {
		out = append(out, countDTO(x))
	}
	return out
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func eventToDTO(e service.Event) eventDTO {
	d := eventDTO{ID: e.ID, RequestID: e.RequestID, At: e.At, Scope: e.Scope, Verdict: e.Verdict, Reason: e.Reason, IP: e.IP, UserAgent: e.UserAgent, TokenHash: e.TokenHash, Detail: e.Detail, UserID: e.UserID, Email: e.Email}
	if len(d.TokenHash) > 12 {
		d.TokenHash = d.TokenHash[:12]
	}
	return d
}

func (h *Handler) ipProfile(c *gin.Context) {
	p, err := h.svc.IPProfileOf(c.Request.Context(), c.Query("ip"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := ipProfileResponse{IP: p.IP, Net: netDTO(p.Net), Pulls: p.Pulls, Failures: p.Failures, First: timePtr(p.First), Last: timePtr(p.Last),
		Accounts: make([]ipAccountDTO, 0, len(p.Accounts)), Families: counts(p.Families), Daily: make([]dayCountDTO, 0, len(p.Daily)),
		Events: make([]eventDTO, 0, len(p.Events)), Listed: p.Listed, Owner: p.Owner, Geo: geoDTO(p.Geo), Node: nodeIPToDTO(p.Node), GatewayHistory: make([]gatewayHistoryRefDTO, 0, len(p.GatewayHistory))}
	for _, a := range p.Accounts {
		out.Accounts = append(out.Accounts, ipAccountDTO(a))
	}
	for _, x := range p.GatewayHistory {
		out.GatewayHistory = append(out.GatewayHistory, gatewayHistoryRefDTO{SourceID: x.SourceID, RequestID: x.RequestID, Kind: x.Kind, At: x.At, UserID: x.UserID, IP: x.IP, Summary: x.Summary})
	}
	for _, d := range p.Daily {
		out.Daily = append(out.Daily, dayCountDTO(d))
	}
	for _, e := range p.Events {
		out.Events = append(out.Events, eventToDTO(e))
	}
	httpx.OK(c, out)
}

type accountIPDTO struct {
	IP    string    `json:"ip"`
	Net   netDTO    `json:"net"`
	Pulls int       `json:"pulls"`
	Last  time.Time `json:"last"`
}

type recentFetchDTO struct {
	At        time.Time `json:"at"`
	RequestID *string   `json:"request_id"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
	Family    string    `json:"family"`
	Result    string    `json:"result"`
}

type accountProfileResponse struct {
	UserID         uuid.UUID              `json:"user_id"`
	Email          string                 `json:"email"`
	Verdict        *verdictDTO            `json:"verdict"`
	Cases          []caseDTO              `json:"cases"`
	IPs            []accountIPDTO         `json:"ips"`
	Families       []countDTO             `json:"families"`
	Daily          []pullDayDTO           `json:"daily"`
	Recent         []recentFetchDTO       `json:"recent"`
	Node           *nodeUsageDTO          `json:"node"`
	Logins         []loginSourceDTO       `json:"logins"`
	GatewayHistory []gatewayHistoryRefDTO `json:"gateway_history"`
}

func verdictToDTO(v service.VerdictView) verdictDTO {
	d := verdictDTO{
		UserID:               v.UserID,
		Email:                v.Email,
		Verdict:              v.Verdict,
		Score:                v.Score,
		Rules:                v.Rules,
		Strong:               v.Strong,
		Disposition:          v.Disposition,
		PrimaryTrack:         v.PrimaryTrack,
		LeakScore:            v.LeakScore,
		AbuseScore:           v.AbuseScore,
		ResellScore:          v.ResellScore,
		ManualReviewRequired: v.ManualReviewRequired,
		ArchiveOnlyNote:      v.ArchiveOnlyNote,
		V2Evidence:           v.V2Evidence,
		UpdatedAt:            v.UpdatedAt,
		Review:               v.Review,
		ReviewedAt:           v.ReviewedAt,
		ReviewedUntil:        v.ReviewedUntil,
		OpenCase:             v.OpenCase,
		Hits:                 make([]hitDTO, 0, len(v.Hits)),
	}
	for _, x := range v.Hits {
		d.Hits = append(d.Hits, hitDTO(x))
	}
	return d
}

func (h *Handler) accountProfile(c *gin.Context) {
	id, ok := idParam(c, "user_id")
	if !ok {
		return
	}
	p, err := h.svc.AccountProfileOf(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := accountProfileResponse{UserID: p.UserID, Email: p.Email, Cases: make([]caseDTO, 0, len(p.Cases)), IPs: make([]accountIPDTO, 0, len(p.IPs)),
		Families: counts(p.Families), Daily: make([]pullDayDTO, 0, len(p.Daily)), Recent: make([]recentFetchDTO, 0, len(p.Recent)), Node: nodeUsageToDTO(p.Node), Logins: make([]loginSourceDTO, 0, len(p.Logins)), GatewayHistory: make([]gatewayHistoryRefDTO, 0, len(p.GatewayHistory))}
	for _, x := range p.Logins {
		out.Logins = append(out.Logins, loginSourceDTO(x))
	}
	if p.Verdict != nil {
		v := verdictToDTO(*p.Verdict)
		out.Verdict = &v
	}
	for _, x := range p.Cases {
		out.Cases = append(out.Cases, caseToDTO(x))
	}
	for _, x := range p.IPs {
		out.IPs = append(out.IPs, accountIPDTO{IP: x.IP, Net: netDTO(x.Net), Pulls: x.Pulls, Last: x.Last})
	}
	for _, x := range p.Daily {
		out.Daily = append(out.Daily, pullDayDTO(x))
	}
	for _, x := range p.Recent {
		out.Recent = append(out.Recent, recentFetchDTO{At: x.At, RequestID: x.RequestID, IP: x.IP, UserAgent: x.UserAgent, Family: x.Family, Result: x.Result})
	}
	for _, x := range p.GatewayHistory {
		out.GatewayHistory = append(out.GatewayHistory, gatewayHistoryRefDTO{SourceID: x.SourceID, RequestID: x.RequestID, Kind: x.Kind, At: x.At, UserID: x.UserID, IP: x.IP, Summary: x.Summary})
	}
	httpx.OK(c, out)
}

type traceMarkRequest struct {
	Text string `json:"text"`
}

type markHitDTO struct {
	Mark         string    `json:"mark"`
	UserID       uuid.UUID `json:"user_id"`
	Email        string    `json:"email"`
	CredentialID uuid.UUID `json:"credential_id"`
	Revoked      bool      `json:"revoked"`
}

type traceMarkResponse struct {
	Hits []markHitDTO `json:"hits"`
}

// traceMark 按订阅内容里的水印标记查回账号；查人是敏感读，后台登录即可。
func (h *Handler) traceMark(c *gin.Context) {
	var req traceMarkRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	hits, err := h.svc.TraceMark(c.Request.Context(), req.Text)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]markHitDTO, 0, len(hits))
	for _, x := range hits {
		out = append(out, markHitDTO(x))
	}
	httpx.OK(c, traceMarkResponse{Hits: out})
}

type loginSourceDTO struct {
	ASN        int64     `json:"asn"`
	Country    string    `json:"country"`
	Kind       string    `json:"kind"`
	Domestic   bool      `json:"domestic"`
	Registered bool      `json:"registered"`
	Hits       int       `json:"hits"`
	FirstAt    time.Time `json:"first_at"`
	LastAt     time.Time `json:"last_at"`
}
