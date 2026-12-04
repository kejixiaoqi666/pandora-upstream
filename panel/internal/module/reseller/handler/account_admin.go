package handler

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// passwordPerMinute 是每个分销商每分钟最多改几次挂靠账号口令（每次一回 Argon2）。
const passwordPerMinute = 20

func rfc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func rfcPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := rfc(*t)
	return &s
}

type sessionDTO struct {
	UserAgent  string `json:"user_agent"`
	CreatedAt  string `json:"created_at"`
	LastSeenAt string `json:"last_seen_at"`
}

type accountDTO struct {
	ID          string  `json:"id"`
	Email       string  `json:"email"`
	Status      string  `json:"status"`
	LastLoginAt *string `json:"last_login_at"`
	// Password 为 null = 客户已改密
	Password *string      `json:"password"`
	Sessions []sessionDTO `json:"sessions"`
}

type fetchDTO struct {
	At       string `json:"at"`
	IP       string `json:"ip"`
	UAFamily string `json:"ua_family"`
	OK       bool   `json:"ok"`
}

type detailResponse struct {
	Usage     any         `json:"usage"`
	Account   *accountDTO `json:"account"`
	Fetches   []fetchDTO  `json:"fetches"`
	Sources7d int         `json:"sources_7d"`
}

// detail 是分销中心详情弹窗：用量、挂靠账号（口令、登录设备）、最近拉取。
func (h *Handler) detail(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	d, err := h.svc.SubscriptionDetail(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := detailResponse{Usage: d.Usage, Fetches: make([]fetchDTO, 0, len(d.Fetches)), Sources7d: d.Sources7d}
	for _, f := range d.Fetches {
		out.Fetches = append(out.Fetches, fetchDTO{At: rfc(f.At), IP: f.IP, UAFamily: f.UAFamily, OK: f.OK})
	}
	if a := d.Account; a != nil {
		acc := &accountDTO{ID: a.ID.String(), Email: a.Email, Status: a.Status, LastLoginAt: rfcPtr(a.LastLoginAt), Sessions: make([]sessionDTO, 0, len(a.Sessions))}
		if a.Password != "" {
			pw := a.Password
			acc.Password = &pw
		}
		for _, s := range a.Sessions {
			acc.Sessions = append(acc.Sessions, sessionDTO{UserAgent: s.UserAgent, CreatedAt: rfc(s.CreatedAt), LastSeenAt: rfc(s.LastSeenAt)})
		}
		out.Account = acc
	}
	httpx.OK(c, out)
}

type passwordRequest struct {
	// Password 不填 = 重新随机生成
	Password string `json:"password"`
}

type passwordResponse struct {
	Password string `json:"password"`
}

// setPassword 给挂靠账号改口令（自设或重新随机），同时踢掉它的全部登录。
func (h *Handler) setPassword(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req passwordRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	pw, err := h.svc.SetAccountPassword(c.Request.Context(), id, req.Password)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, passwordResponse{Password: pw})
}

// revokeSessions 把挂靠账号踢下线。
func (h *Handler) revokeSessions(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := h.svc.RevokeAccountSessions(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// accountFields 给列表这一页补上挂靠账号的状态与口令。
func (h *Handler) accountFields(c *gin.Context, items []itemDTO, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	infos, err := h.svc.AccountPasswords(c.Request.Context(), ids)
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].AccountID == nil {
			continue
		}
		aid, err := uuid.Parse(*items[i].AccountID)
		if err != nil {
			continue
		}
		info := infos[aid]
		items[i].AccountStatus = info.Status
		if info.Password != "" {
			pw := info.Password
			items[i].AccountPassword = &pw
		}
	}
	return nil
}
