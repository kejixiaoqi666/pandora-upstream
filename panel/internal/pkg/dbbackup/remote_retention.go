package dbbackup

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"time"
)

// 异地（WebDAV）留存（合并待拍板第 13 项）：每天的留 RemoteDailyDays 天，再往前每周留最新一份、留 RemoteWeeklyWeeks 周，
// 再往前每月留最新一份、留 RemoteMonthlyMonths 个月；最新一份无论多旧都不删（备份停了很久时，远端至少还有一份）。
// 只认本工具上传的三种对象（归档、校验文件、签名清单），远端目录里别的文件一概不碰。
const (
	RemoteDailyDays     = 14
	RemoteWeeklyWeeks   = 8
	RemoteMonthlyMonths = 12
	maxListingBytes     = 4 << 20
	remoteDeleteMax     = 200 // 一次最多删这么多份（每份三个对象），先删最旧的，剩下的下一次接着删
)

// remoteBackupID 从远端对象名取备份 ID（UTC 时间戳）；不是本工具的对象返回空串。
var remoteBackupID = regexp.MustCompile(`^pandora-postgres-([0-9]{8}T[0-9]{6}Z)\.(?:dump\.age(?:\.sha256)?|manifest\.json)$`)

// RemoteRetention 从远端已有的备份 ID 里挑出该删的（按时间新到旧排过），now 是当前时刻。纯函数，单测直接测它。
func RemoteRetention(ids []string, now time.Time) []string {
	type item struct {
		id string
		at time.Time
	}
	var items []item
	for _, id := range ids {
		at, err := time.Parse("20060102T150405Z", id)
		if err == nil {
			items = append(items, item{id, at})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.After(items[j].at) })
	keep := map[string]bool{}
	if len(items) > 0 {
		keep[items[0].id] = true // 最新一份
	}
	weeks, months := map[string]bool{}, map[string]bool{}
	dailyFrom := now.AddDate(0, 0, -RemoteDailyDays)
	weeklyFrom := now.AddDate(0, 0, -7*RemoteWeeklyWeeks)
	monthlyFrom := now.AddDate(0, -RemoteMonthlyMonths, 0)
	for _, it := range items { // 新到旧：每个周、月先遇到的就是那一段最新的一份
		y, w := it.at.ISOWeek()
		wk := fmt.Sprintf("%d-W%02d", y, w)
		mo := it.at.Format("2006-01")
		switch {
		case !it.at.Before(dailyFrom):
			keep[it.id] = true
		case !it.at.Before(weeklyFrom) && !weeks[wk]:
			keep[it.id] = true
		case !it.at.Before(monthlyFrom) && !months[mo]:
			keep[it.id] = true
		}
		weeks[wk], months[mo] = true, true
	}
	var drop []string
	for _, it := range items {
		if !keep[it.id] {
			drop = append(drop, it.id)
		}
	}
	return drop
}

// PruneRemote 列远端目录，按 RemoteRetention 删过期的备份（归档、校验文件、清单一起删），返回删掉的份数。
// 列不出来或解析不了就什么都不删；积压超过 remoteDeleteMax 份时这次只删最旧的那些（初次启用时远端可能已积了很多份）。
func (c *WebDAVClient) PruneRemote(ctx context.Context, now time.Time) (int, error) {
	names, err := c.list(ctx)
	if err != nil {
		return 0, err
	}
	present := map[string]bool{}
	seen := map[string]bool{}
	var ids []string
	for _, n := range names {
		m := remoteBackupID.FindStringSubmatch(n)
		if m == nil {
			continue
		}
		present[n] = true
		if !seen[m[1]] {
			seen[m[1]] = true
			ids = append(ids, m[1])
		}
	}
	drop := RemoteRetention(ids, now) // 新到旧
	if len(drop) > remoteDeleteMax {
		drop = drop[len(drop)-remoteDeleteMax:]
	}
	for i, id := range drop {
		// 先删归档，再删校验文件与清单：中途失败时远端不会留下「有清单没归档」之外的半份
		for _, suffix := range []string{".dump.age", ".dump.age.sha256", ".manifest.json"} {
			name := "pandora-postgres-" + id + suffix
			if !present[name] {
				continue
			}
			if err := c.delete(ctx, name); err != nil {
				return i, err
			}
		}
	}
	return len(drop), nil
}

type davMultistatus struct {
	Responses []struct {
		Href string `xml:"href"`
	} `xml:"response"`
}

// list 用 PROPFIND Depth: 1 列远端备份目录，返回其中对象的文件名（不含目录本身）。
func (c *WebDAVClient) list(ctx context.Context) ([]string, error) {
	req, err := c.request(ctx, "PROPFIND", "", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", "1")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("WebDAV 列目录失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, statusError("列目录", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListingBytes+1))
	if err != nil || len(raw) > maxListingBytes {
		return nil, errors.New("WebDAV 目录列表读取失败或过大")
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, errors.New("WebDAV 目录列表解析失败")
	}
	var out []string
	for _, r := range ms.Responses {
		u, err := url.Parse(r.Href)
		if err != nil {
			continue
		}
		if name := path.Base(u.Path); name != "" && name != "/" && name != "." {
			out = append(out, name)
		}
	}
	return out, nil
}
