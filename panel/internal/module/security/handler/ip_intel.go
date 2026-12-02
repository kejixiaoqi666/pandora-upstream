package handler

// 后台「IP 情报」页的两个只读接口：汇总（关键数与四张图）与来源档案表。响应形状照前端 screens/ipintel/schemas.ts。

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

const (
	ipIntelPageDefault = 20
	ipIntelPageMax     = 100
	ipIntelQMax        = 100
)

// registerIPIntel 挂 IP 情报的路由：只读，要登录，不要重新认证。
func (h *Handler) registerIPIntel(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/node-defense/ip-intel/summary", k.RequireAuth, h.ipIntelSummary)
	v1.GET("/node-defense/ip-intel/sources", k.RequireAuth, h.ipIntelSources)
	v1.GET("/node-defense/ip-intel/top", k.RequireAuth, h.ipIntelTop)
}

type ipIntelTopEntryDTO struct {
	Prefix    string          `json:"prefix"`
	Net       defenseClassDTO `json:"net"`
	Owner     string          `json:"owner"`
	OwnerFrom string          `json:"owner_from"`
	Bans      int64           `json:"bans"`
	Events    int64           `json:"events"`
	Throttled int64           `json:"throttled"`
	Servers   int64           `json:"servers"`
	LastSeen  *time.Time      `json:"last_seen"`
	Live      bool            `json:"live"`
}

type ipIntelTopDTO struct {
	GeneratedAt time.Time            `json:"generated_at"`
	Days        int                  `json:"days"`
	ByBans      []ipIntelTopEntryDTO `json:"by_bans"`
	ByEvents    []ipIntelTopEntryDTO `json:"by_events"`
}

func ipIntelTopEntries(in []service.IPIntelTopEntry) []ipIntelTopEntryDTO {
	out := make([]ipIntelTopEntryDTO, 0, len(in))
	for _, e := range in {
		out = append(out, ipIntelTopEntryDTO{Prefix: e.Prefix, Net: classDTOFromNet(e.Net), Owner: e.Owner, OwnerFrom: e.OwnerFrom,
			Bans: e.Bans, Events: e.Events, Throttled: e.Throttled, Servers: e.Servers, LastSeen: e.LastSeen, Live: e.Live})
	}
	return out
}

func (h *Handler) ipIntelTop(c *gin.Context) {
	days, ok := ipIntelDays(c)
	if !ok {
		return
	}
	v, err := h.svc.IPIntelTop(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, ipIntelTopDTO{GeneratedAt: v.GeneratedAt, Days: v.Days, ByBans: ipIntelTopEntries(v.ByBans), ByEvents: ipIntelTopEntries(v.ByEvents)})
}

// ipIntelCats 是原因归类的固定键序，趋势每天都带齐，前端不用判缺。
var ipIntelCats = []string{
	service.IPIntelCatScan, service.IPIntelCatProbe, service.IPIntelCatAuth, service.IPIntelCatDatacenter,
	service.IPIntelCatPersistent, service.IPIntelCatManual, service.IPIntelCatOther,
}

type ipIntelBucketDTO struct {
	Key string `json:"key"`
	N   int64  `json:"n"`
}

type ipIntelDayDTO struct {
	Day   string           `json:"day"`
	Total int64            `json:"total"`
	ByCat map[string]int64 `json:"by_cat"`
}

type ipIntelCardsDTO struct {
	Active         int64 `json:"active"`
	NewToday       int64 `json:"new_today"`
	NewYesterday   int64 `json:"new_yesterday"`
	Repeat         int64 `json:"repeat"`
	Dropped        int64 `json:"dropped"`
	WouldDrop      int64 `json:"would_drop"`
	LongestSeconds int64 `json:"longest_seconds"`
	Pending        int64 `json:"pending"`
}

type ipIntelPolicyDTO struct {
	Mode     string `json:"mode"`
	Prefixes int64  `json:"prefixes"`
}

type ipIntelSummaryDTO struct {
	GeneratedAt time.Time          `json:"generated_at"`
	Days        int                `json:"days"`
	Cards       ipIntelCardsDTO    `json:"cards"`
	Trend       []ipIntelDayDTO    `json:"trend"`
	Categories  []ipIntelBucketDTO `json:"categories"`
	Durations   []ipIntelBucketDTO `json:"durations"`
	Kinds       []ipIntelBucketDTO `json:"kinds"`
	Policy      ipIntelPolicyDTO   `json:"policy"`
	Truncated   bool               `json:"truncated"`
}

func ipIntelBuckets(in []service.IPIntelBucket) []ipIntelBucketDTO {
	out := make([]ipIntelBucketDTO, 0, len(in))
	for _, b := range in {
		out = append(out, ipIntelBucketDTO(b))
	}
	return out
}

// ipIntelDays 解析统计窗口（7 或 30，缺省 30）；不合规时已写好 422，返回 false。
func ipIntelDays(c *gin.Context) (int, bool) {
	days := 30
	if raw := c.Query("days"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || (v != 7 && v != 30) {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "只能是 7 或 30"}))
			return 0, false
		}
		days = v
	}
	return days, true
}

func (h *Handler) ipIntelSummary(c *gin.Context) {
	days, ok := ipIntelDays(c)
	if !ok {
		return
	}
	v, err := h.svc.IPIntelSummary(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := ipIntelSummaryDTO{
		GeneratedAt: v.GeneratedAt, Days: v.Days,
		Cards:      ipIntelCardsDTO(v.Cards),
		Trend:      make([]ipIntelDayDTO, 0, len(v.Trend)),
		Categories: ipIntelBuckets(v.Categories), Durations: ipIntelBuckets(v.Durations), Kinds: ipIntelBuckets(v.Kinds),
		Policy: ipIntelPolicyDTO(v.Policy), Truncated: v.Truncated,
	}
	for _, d := range v.Trend {
		by := make(map[string]int64, len(ipIntelCats))
		for _, k := range ipIntelCats {
			by[k] = d.ByCat[k]
		}
		out.Trend = append(out.Trend, ipIntelDayDTO{Day: d.Day, Total: d.Total, ByCat: by})
	}
	httpx.OK(c, out)
}

type ipIntelActionDTO struct {
	Scenario string `json:"scenario"`
	Events   int64  `json:"events"`
}

type ipIntelSourceDTO struct {
	Prefix     string             `json:"prefix"`
	Net        defenseClassDTO    `json:"net"`
	Owner      string             `json:"owner"`
	OwnerFrom  string             `json:"owner_from"` // qqwry 纯真 / fallback 补漏 / 空
	Status     string             `json:"status"`     // live / pending / expired / revoked
	LiveUntil  *time.Time         `json:"live_until"`
	Category   string             `json:"category"`
	Origin     string             `json:"origin"`
	Bans       int64              `json:"bans"`
	MaxStrikes int32              `json:"max_strikes"`
	SetSeconds int64              `json:"set_seconds"`
	EffSeconds int64              `json:"eff_seconds"`
	FirstBan   time.Time          `json:"first_ban"`
	LastBan    time.Time          `json:"last_ban"`
	Actions    []ipIntelActionDTO `json:"actions"`
	Events     int64              `json:"events"`
	LastSeen   *time.Time         `json:"last_seen"`
	Servers    int64              `json:"servers"`
	Daily      []int64            `json:"daily"`
}

type ipIntelTabsDTO struct {
	All     int64 `json:"all"`
	Live    int64 `json:"live"`
	Repeat  int64 `json:"repeat"`
	Pending int64 `json:"pending"`
	Ended   int64 `json:"ended"`
}

type ipIntelSourcesDTO struct {
	Total     int64              `json:"total"`
	Counts    ipIntelTabsDTO     `json:"counts"`
	Truncated bool               `json:"truncated"`
	Sources   []ipIntelSourceDTO `json:"sources"`
}

func (h *Handler) ipIntelSources(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, ipIntelPageDefault, ipIntelPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	q := strings.TrimSpace(c.Query("q"))
	if utf8.RuneCountInString(q) > ipIntelQMax {
		httpx.Fail(c, errs.Invalid(map[string]string{"q": "搜索词太长"}))
		return
	}
	v, err := h.svc.IPIntelSources(c.Request.Context(), service.IPIntelFilter{
		Status: c.Query("status"), Kind: c.Query("kind"), Category: c.Query("category"), Q: q, Sort: c.Query("sort"), Limit: limit, Offset: offset,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := ipIntelSourcesDTO{Total: v.Total, Counts: ipIntelTabsDTO(v.Counts), Truncated: v.Truncated, Sources: make([]ipIntelSourceDTO, 0, len(v.Sources))}
	for _, s := range v.Sources {
		acts := make([]ipIntelActionDTO, 0, len(s.Actions))
		for _, a := range s.Actions {
			acts = append(acts, ipIntelActionDTO(a))
		}
		out.Sources = append(out.Sources, ipIntelSourceDTO{
			Prefix: s.Prefix, Net: classDTOFromNet(s.Net), Owner: s.Owner, OwnerFrom: s.OwnerFrom, Status: s.Status, LiveUntil: s.LiveUntil,
			Category: s.Category, Origin: s.Origin, Bans: s.Bans, MaxStrikes: s.MaxStrikes, SetSeconds: s.SetSeconds, EffSeconds: s.EffSeconds,
			FirstBan: s.FirstBan, LastBan: s.LastBan, Actions: acts, Events: s.Events, LastSeen: s.LastSeen, Servers: s.Servers, Daily: s.Daily,
		})
	}
	httpx.OK(c, out)
}

// classDTOFromNet 把来源网络信息写成与防御总览同形的 class（evidence 在这里不展开，给空数组）。
func classDTOFromNet(n service.NetInfo) defenseClassDTO {
	return defenseClassDTO{Kind: n.Kind, Confidence: n.Confidence, Domestic: n.Domestic, ASN: n.ASN, ASName: n.ASName, Country: n.Country, Evidence: []string{}}
}
