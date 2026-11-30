package repo

// 来源画像要读的小时汇总与入站数（docs/node-defense/DESIGN.md 第 5 节）。

import (
	"context"
	"net/netip"
	"time"
)

// SourceHourRow 是一个来源一个小时一台服务器一个场景（与子原因）的汇总，入站已合并。
type SourceHourRow struct {
	HourStart           time.Time `gorm:"column:hour_start"`
	ServerID            string    `gorm:"column:server_id"`
	Source              string    `gorm:"column:source"` // host(source)
	Scenario            int       `gorm:"column:scenario"`
	Detail              int       `gorm:"column:detail"`
	EventCount          int64     `gorm:"column:event_count"`
	MaxLevel            int       `gorm:"column:max_level"`
	Authenticated       bool      `gorm:"column:authenticated"`
	PortPairs           int64     `gorm:"column:port_pairs"`
	PortSame            int64     `gorm:"column:port_same"`
	PortSeq             int64     `gorm:"column:port_seq"`
	DistinctCredentials int64     `gorm:"column:distinct_credentials"`
}

// DefenseSourceHours 一次读多个来源自 since 起的小时汇总（走 (source, hour_start) 索引）。入站维度在这里合并掉：
// 画像的入站数另由 DefenseSourceInbounds 数，按入站拆开的行会让「同一小时」被算成多行。
func (r *Repo) DefenseSourceHours(ctx context.Context, sources []string, since time.Time) ([]SourceHourRow, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	var out []SourceHourRow
	err := r.d.Conn(ctx).Raw(`
		SELECT hour_start, server_id::text AS server_id, host(source) AS source, scenario, detail,
		       sum(event_count)::bigint AS event_count, max(max_level) AS max_level, bool_or(authenticated) AS authenticated,
		       sum(port_pairs)::bigint AS port_pairs, sum(port_same)::bigint AS port_same, sum(port_seq)::bigint AS port_seq,
		       max(distinct_credentials)::bigint AS distinct_credentials
		  FROM node_defense_hourly WHERE source = ANY(?::inet[]) AND hour_start >= ?
		 GROUP BY hour_start, server_id, source, scenario, detail`, inetArray(sources), since).Scan(&out).Error
	return out, err
}

// DefenseSourceInbounds 读每个来源自 since 起碰过的不同入站数（小时汇总里带入站标签的行；监听层没有标签的不算）。
func (r *Repo) DefenseSourceInbounds(ctx context.Context, sources []string, since time.Time) (map[string]int, error) {
	out := map[string]int{}
	if len(sources) == 0 {
		return out, nil
	}
	var rows []struct {
		Source   string `gorm:"column:source"`
		Inbounds int    `gorm:"column:inbounds"`
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT host(source) AS source, count(DISTINCT inbound)::int AS inbounds
		  FROM node_defense_hourly WHERE source = ANY(?::inet[]) AND inbound <> '' AND hour_start >= ? GROUP BY source`,
		inetArray(sources), since).Scan(&rows).Error
	for _, row := range rows {
		out[row.Source] = row.Inbounds
	}
	return out, err
}

// inetArray 把来源键列表写成 PostgreSQL 数组字面量：IPv4 写地址，IPv6 写 /64 前缀（库里 IPv6 来源就是带 /64 掩码的 inet，掩码不同比不相等）。
// 只收能被 netip 解析的，其余丢弃，所以字面量里不会有引号、逗号或花括号。
func inetArray(keys []string) string {
	b := make([]byte, 0, 16*len(keys)+2)
	b = append(b, '{')
	n := 0
	for _, k := range keys {
		var text string
		if p, err := netip.ParsePrefix(k); err == nil {
			text = p.Masked().String()
		} else if ip, err := netip.ParseAddr(k); err == nil {
			text = ip.WithZone("").String()
		} else {
			continue
		}
		if n > 0 {
			b = append(b, ',')
		}
		b = append(b, text...)
		n++
	}
	return string(append(b, '}'))
}

// DefenseSourceTotals 读每个来源在小时汇总保留期内的事件合计与最近一次出现。
// 用户详情的防御视图用它回答「这个 IP 在节点上有多吵、最后一次是什么时候」。
// 结果的键是 host(source)：IPv4 是地址，IPv6 是**不带掩码**的地址（来源键是 /64，调用方要自己归一）。
type SourceTotalsRow struct {
	Source   string `gorm:"column:source"`
	Events   int64  `gorm:"column:events"`
	LastSeen string `gorm:"column:last_seen"`
}

func (r *Repo) DefenseSourceTotals(ctx context.Context, sources []string) (map[string]SourceTotalsRow, error) {
	out := map[string]SourceTotalsRow{}
	if len(sources) == 0 {
		return out, nil
	}
	var rows []SourceTotalsRow
	// 最近一次出现取小时粒度（小时汇总的 last 只到小时），够用且不用扫原始事件表
	err := r.d.Conn(ctx).Raw(`
		SELECT host(source) AS source,
		       sum(event_count)::bigint AS events,
		       to_char(max(hour_start) + interval '1 hour', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') AS last_seen
		  FROM node_defense_hourly
		 WHERE source = ANY(?::inet[])
		 GROUP BY host(source)`, inetArray(sources)).Scan(&rows).Error
	for _, row := range rows {
		out[row.Source] = row
	}
	return out, err
}

// ActiveDefenseRulesForSources 读这些来源当前生效的丢弃规则（按前缀匹配：规则前缀包含来源时算命中）。
// 用户详情要回答「这个 IP 现在是不是被封着、到什么时候」，所以只取 status = 'active' 且未到期的。
func (r *Repo) ActiveDefenseRulesForSources(ctx context.Context, sources []string, now time.Time) (map[string][]DefenseRuleRow, error) {
	out := map[string][]DefenseRuleRow{}
	if len(sources) == 0 {
		return out, nil
	}
	var rows []DefenseRuleRow
	err := r.d.Conn(ctx).Raw(`
		SELECT `+defenseRuleCols+`
		  FROM node_defense_rules
		 WHERE status = 'active' AND expires_at > ?
		   AND prefix && ANY(?::inet[])`, now, inetArray(sources)).Scan(&rows).Error
	if err != nil {
		return out, err
	}
	// && 是「有交集」，还要确认规则前缀真的把来源包住（例：规则 /16 命中来源 /32；反过来不算）
	for _, row := range rows {
		p, err := netip.ParsePrefix(row.Prefix)
		if err != nil {
			continue
		}
		for _, src := range sources {
			var a netip.Addr
			if ip, err := netip.ParseAddr(src); err == nil {
				a = ip
			} else if srcPfx, err := netip.ParsePrefix(src); err == nil {
				a = srcPfx.Addr()
			} else {
				continue
			}
			if p.Contains(a) {
				out[src] = append(out[src], row)
			}
		}
	}
	return out, nil
}
