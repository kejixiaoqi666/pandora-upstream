package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// ownerChunk 是按 id 批量交给别的模块读（订阅的主人、最近付费）时每批的个数。
	ownerChunk = 5000
	// userTrafficTop 是用户流量排行给出的名次数。
	userTrafficTop = 10
	// siteTrafficTop 是网站排行给出的名次数。
	siteTrafficTop = 50
	// trafficDayUnitMax 是按天画的最长区间（天），再长按月。
	trafficDayUnitMax = 92
)

// NodeTraffic 给一段时间的节点流量：合计、按小时 / 天 / 月的走势、每个节点各多少（实际字节，不乘倍率）。
func (s *Service) NodeTraffic(ctx context.Context, q TrafficQuery) (NodeTraffic, error) {
	node := ""
	if q.NodeID != nil {
		node = q.NodeID.String()
	}
	key := fmt.Sprintf("report:v2:traffic:nodes:%s:%s:%s:%s", q.Period, q.From, q.To, node)
	return cached(ctx, s, key, func(ctx context.Context) (NodeTraffic, error) {
		return s.loadNodeTraffic(ctx, q)
	})
}

func (s *Service) loadNodeTraffic(ctx context.Context, q TrafficQuery) (NodeTraffic, error) {
	loc, err := s.location(ctx)
	if err != nil {
		return NodeTraffic{}, err
	}
	since, ok, err := s.deps.Usage.OldestNodeTraffic(ctx, q.NodeID)
	if err != nil {
		return NodeTraffic{}, err
	}
	w, err := s.trafficWindow(q, loc, since, ok)
	if err != nil {
		return NodeTraffic{}, err
	}
	unit := trafficUnit(w, q.Period)
	rows, err := s.deps.Usage.NodeTrafficBuckets(ctx, w.from.UTC(), w.end.UTC(), unit, loc.String(), q.NodeID)
	if err != nil {
		return NodeTraffic{}, err
	}

	out := NodeTraffic{TrafficRange: w.TrafficRange, Unit: unit, Points: []TrafficPoint{}, Items: []NodeTrafficItem{}}
	layout := trafficLayouts[unit]
	byAt := map[string]TrafficPoint{}
	byNode := map[uuid.UUID]*NodeTrafficItem{}
	ids := []uuid.UUID{}
	for _, r := range rows {
		out.Upload += r.Upload
		out.Download += r.Download
		at := r.At.Format(layout)
		p := byAt[at]
		p.Upload += r.Upload
		p.Download += r.Download
		byAt[at] = p
		it := byNode[r.NodeID]
		if it == nil {
			it = &NodeTrafficItem{NodeID: r.NodeID}
			byNode[r.NodeID] = it
			ids = append(ids, r.NodeID)
		}
		it.Upload += r.Upload
		it.Download += r.Download
	}
	if ok {
		for _, at := range trafficBuckets(w, since, s.now(), unit) {
			p := byAt[at]
			p.At = at
			out.Points = append(out.Points, p)
		}
	}

	labels, err := s.deps.Nodes.NodeLabels(ctx, ids)
	if err != nil {
		return NodeTraffic{}, err
	}
	for _, id := range ids {
		it := byNode[id]
		l := labels[id]
		it.Name, it.DisplayName, it.CountryCode, it.Deleted = l.Name, l.DisplayName, l.CountryCode, l.Deleted
		out.Items = append(out.Items, *it)
	}
	sort.Slice(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if at, bt := a.Upload+a.Download, b.Upload+b.Download; at != bt {
			return at > bt
		}
		return a.NodeID.String() < b.NodeID.String()
	})
	return out, nil
}

// UserTraffic 给一段时间按入账字节排序的用户排行（只给脱敏邮箱）。
func (s *Service) UserTraffic(ctx context.Context, q TrafficQuery) (UserTraffic, error) {
	key := fmt.Sprintf("report:v2:traffic:users:%s:%s:%s", q.Period, q.From, q.To)
	return cached(ctx, s, key, func(ctx context.Context) (UserTraffic, error) {
		return s.loadUserTraffic(ctx, q)
	})
}

func (s *Service) loadUserTraffic(ctx context.Context, q TrafficQuery) (UserTraffic, error) {
	loc, err := s.location(ctx)
	if err != nil {
		return UserTraffic{}, err
	}
	since, ok, err := s.deps.Usage.OldestUserTraffic(ctx)
	if err != nil {
		return UserTraffic{}, err
	}
	w, err := s.trafficWindow(q, loc, since, ok)
	if err != nil {
		return UserTraffic{}, err
	}
	subs, err := s.deps.Usage.TrafficBySubscription(ctx, w.from.UTC(), w.end.UTC())
	if err != nil {
		return UserTraffic{}, err
	}

	out := UserTraffic{TrafficRange: w.TrafficRange, Items: []UserTrafficItem{}}
	subIDs := make([]uuid.UUID, len(subs))
	for i, sub := range subs {
		out.Upload += sub.Upload
		out.Download += sub.Download
		subIDs[i] = sub.SubscriptionID
	}
	ownerMap := map[uuid.UUID]uuid.UUID{}
	for i := 0; i < len(subIDs); i += ownerChunk {
		m, err := s.deps.Subscriptions.OwnersBySubscription(ctx, subIDs[i:min(i+ownerChunk, len(subIDs))])
		if err != nil {
			return UserTraffic{}, err
		}
		for k, v := range m {
			ownerMap[k] = v
		}
	}

	byUser := map[uuid.UUID]*UserTrafficItem{}
	for _, sub := range subs {
		uid, ok := ownerMap[sub.SubscriptionID]
		if !ok {
			continue
		}
		it := byUser[uid]
		if it == nil {
			it = &UserTrafficItem{UserID: uid}
			byUser[uid] = it
		}
		it.Upload += sub.Upload
		it.Download += sub.Download
		it.SubscriptionCount++
	}
	for _, it := range byUser {
		out.Items = append(out.Items, *it)
	}
	sort.Slice(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if at, bt := a.Upload+a.Download, b.Upload+b.Download; at != bt {
			return at > bt
		}
		return a.UserID.String() < b.UserID.String()
	})
	if len(out.Items) > userTrafficTop {
		out.Items = out.Items[:userTrafficTop]
	}
	if len(out.Items) == 0 {
		return out, nil
	}

	userIDs := make([]uuid.UUID, len(out.Items))
	for i, it := range out.Items {
		userIDs[i] = it.UserID
	}
	emails, err := s.deps.Users.Emails(ctx, userIDs)
	if err != nil {
		return UserTraffic{}, err
	}
	for i := range out.Items {
		out.Items[i].EmailMasked = "***"
		if e, ok := emails[out.Items[i].UserID]; ok {
			out.Items[i].EmailMasked = maskEmail(e)
		}
	}
	return out, nil
}

// SiteTraffic 给一段时间里访问的订阅最多的网站。
func (s *Service) SiteTraffic(ctx context.Context, q TrafficQuery) (SiteTraffic, error) {
	key := fmt.Sprintf("report:v2:traffic:sites:%s:%s:%s", q.Period, q.From, q.To)
	return cached(ctx, s, key, func(ctx context.Context) (SiteTraffic, error) {
		return s.loadSiteTraffic(ctx, q)
	})
}

func (s *Service) loadSiteTraffic(ctx context.Context, q TrafficQuery) (SiteTraffic, error) {
	loc, err := s.location(ctx)
	if err != nil {
		return SiteTraffic{}, err
	}
	day, err := s.deps.Sites.OldestSiteDay(ctx)
	if err != nil {
		return SiteTraffic{}, err
	}
	var since time.Time
	if day != "" {
		if since, err = time.ParseInLocation(time.DateOnly, day, loc); err != nil {
			return SiteTraffic{}, err
		}
	}
	w, err := s.trafficWindow(q, loc, since, day != "")
	if err != nil {
		return SiteTraffic{}, err
	}
	enabled, err := s.deps.Sites.Enabled(ctx)
	if err != nil {
		return SiteTraffic{}, err
	}
	top, err := s.deps.Sites.TopSites(ctx, w.From, w.To, siteTrafficTop)
	if err != nil {
		return SiteTraffic{}, err
	}
	out := SiteTraffic{TrafficRange: w.TrafficRange, Enabled: enabled, Users: top.Users, Items: make([]SiteTrafficItem, 0, len(top.Items))}
	for _, it := range top.Items {
		out.Items = append(out.Items, SiteTrafficItem(it))
	}
	return out, nil
}

// trafficWindow 是算好的区间：from、end 是站点时区的零点，统计 [from, end)。
type trafficWindow struct {
	TrafficRange
	from, end time.Time
}

// trafficWindow 校验查询并算出区间；since 是还留着的最早一小时（hasData=false 时没有）。
func (s *Service) trafficWindow(q TrafficQuery, loc *time.Location, since time.Time, hasData bool) (trafficWindow, error) {
	today := midnight(s.now(), loc)
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
	sinceDay := today
	if hasData {
		sinceDay = midnight(since, loc)
	}

	period := q.Period
	if period == "" {
		period = "month"
	}
	from, to := today, today
	switch period {
	case "today":
	case "7d":
		from = addDays(today, -6)
	case "month":
		from = month
	case "last_month":
		from, to = month.AddDate(0, -1, 0), addDays(month, -1)
	case "all":
		from = sinceDay
	case "custom":
		var err error
		if from, to, err = customTrafficDays(q, loc, today); err != nil {
			return trafficWindow{}, err
		}
	default:
		return trafficWindow{}, errs.Invalid(map[string]string{"period": "只支持 today、7d、month、last_month、all、custom"})
	}

	w := trafficWindow{TrafficRange: TrafficRange{Period: period, From: dayString(from), To: dayString(to)}, from: from, end: addDays(to, 1)}
	if hasData {
		w.Since = dayString(sinceDay)
	}
	return w, nil
}

func customTrafficDays(q TrafficQuery, loc *time.Location, today time.Time) (from, to time.Time, err error) {
	fields := map[string]string{}
	parse := func(field, v string) time.Time {
		d, err := time.ParseInLocation(time.DateOnly, v, loc)
		if err != nil {
			fields[field] = "请选择日期"
		} else if d.After(today) {
			fields[field] = "不能晚于今天"
		}
		return d
	}
	from, to = parse("from", q.From), parse("to", q.To)
	if len(fields) == 0 && from.After(to) {
		fields["to"] = "不能早于开始日期"
	}
	if len(fields) > 0 {
		return from, to, errs.Invalid(fields)
	}
	return from, to, nil
}

// trafficLayouts 是各单位的桶键写法。
var trafficLayouts = map[string]string{"hour": "2006-01-02T15", "day": time.DateOnly, "month": "2006-01"}

// trafficUnit 选走势的单位：只有一天按小时，累计与超过 trafficDayUnitMax 天的按月，其余按天。
func trafficUnit(w trafficWindow, period string) string {
	switch {
	case period == "all" || w.end.After(addDays(w.from, trafficDayUnitMax)):
		return "month"
	case w.end.Equal(addDays(w.from, 1)):
		return "hour"
	default:
		return "day"
	}
}

// trafficBuckets 列出区间里连续的桶键：从有数据的那一桶起（更早的没有记录，不画成 0），到现在为止。
func trafficBuckets(w trafficWindow, since, now time.Time, unit string) []string {
	loc := w.from.Location()
	from, end := w.from, w.end
	if since.After(from) {
		from = since.In(loc)
	}
	if now.Before(end) {
		end = now.In(loc)
	}
	var next func(time.Time) time.Time
	switch unit {
	case "hour":
		next = func(t time.Time) time.Time { return t.Add(time.Hour) }
	case "day":
		from = midnight(from, loc)
		next = func(t time.Time) time.Time { return addDays(t, 1) }
	default:
		from = time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, loc)
		next = func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }
	}
	out := []string{}
	for t := from; t.Before(end); t = next(t) {
		at := t.Format(trafficLayouts[unit])
		// 夏令时往回拨的那一小时，当地时间出现两次，库里也并在一桶
		if len(out) == 0 || out[len(out)-1] != at {
			out = append(out, at)
		}
	}
	return out
}

// maskEmail 只留本地部分的第一个字符与小写域名，如 a***@example.test；格式不对给 ***。
func maskEmail(e string) string {
	at := strings.LastIndex(e, "@")
	if at <= 0 || at == len(e)-1 {
		return "***"
	}
	r, _ := utf8.DecodeRuneInString(e[:at])
	return string(r) + "***@" + strings.ToLower(e[at+1:])
}
