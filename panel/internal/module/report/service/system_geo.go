package service

import (
	"fmt"
	"strings"
	"time"
)

// geoDBWarnDays：IP 归属地库的库日期超过这么多天就告警。库只装发布包钉住的版本（不在面板机上自动更新），
// 所以这条告警的意思是「这一版钉的库旧了」，处理是发版时换钉（panel/deploy/RUNBOOK.md 第 20 章）。
const geoDBWarnDays = 90

// GeoDBVersion 是一份 IP 库的名字与库自带的构建日期。
type GeoDBVersion struct {
	Name    string // 给运维看的中文名，如「ip2region IPv4 库」
	BuiltAt time.Time
	// Informational 为真只显示库日期，不参与「超过 90 天」告警（纯真官方版要登记取密钥，没有免费自动更新来源，旧了也不该一直告警）
	Informational bool
}

// GeoDBVersions 列出此刻加载的 IP 库及其库日期，由 app 装配；没加载的库不在列表里。
type GeoDBVersions interface {
	GeoDBVersions() []GeoDBVersion
}

// geoDBComponent：IP 归属地库的版本。库日期超过 geoDBWarnDays 天告警，只会是 ok / warn（库旧了不影响面板运行，只影响归属地准确度）。
// 一个库都没加载是 unknown（归属地留空，面板照常工作）。
func (s *Service) geoDBComponent(now time.Time) Component {
	c := Component{Key: "geo_db", State: StateUnknown, Metrics: map[string]any{}}
	if s.deps.GeoDBs == nil {
		c.Message = "没有接入 IP 库"
		return c
	}
	vs := s.deps.GeoDBs.GeoDBVersions()
	if len(vs) == 0 {
		c.Message = "没有加载任何 IP 库，归属地留空"
		return c
	}
	dbs := make([]map[string]any, 0, len(vs))
	var old []string
	oldest := 0
	for _, v := range vs {
		row := map[string]any{"name": v.Name, "built_on": "", "days_old": nil}
		if !v.BuiltAt.IsZero() {
			days := int(now.Sub(v.BuiltAt).Hours() / 24)
			if days < 0 {
				days = 0
			}
			row["built_on"], row["days_old"] = v.BuiltAt.UTC().Format("2006-01-02"), days
			if !v.Informational {
				oldest = max(oldest, days)
				if days > geoDBWarnDays {
					old = append(old, fmt.Sprintf("%s（%d 天）", v.Name, days))
				}
			}
		}
		dbs = append(dbs, row)
	}
	c.Metrics["dbs"], c.Metrics["oldest_days"] = dbs, oldest
	if len(old) == 0 {
		c.State = StateOK
		return c
	}
	c.State = StateWarn
	c.Message = fmt.Sprintf("这一版钉的 IP 库超过 %d 天：%s。发版时换钉（RUNBOOK 第 20 章）", geoDBWarnDays, strings.Join(old, "、"))
	return c
}
