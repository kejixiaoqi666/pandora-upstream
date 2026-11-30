package app

import (
	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/aegispanel/aegis/internal/pkg/qqwry"
)

// reportGeoDBs 给系统状态的「IP 归属地库」一项列出已加载的库及库日期：ip2region、外部 MMDB 库、纯真库。
type reportGeoDBs struct {
	geo *geoip.Resolver
	qq  *qqwry.DB
}

func (r reportGeoDBs) GeoDBVersions() []reportsvc.GeoDBVersion {
	var out []reportsvc.GeoDBVersion
	for _, v := range r.geo.Versions() {
		out = append(out, reportsvc.GeoDBVersion{Name: v.Name, BuiltAt: v.BuiltAt})
	}
	if r.qq != nil {
		out = append(out, reportsvc.GeoDBVersion{Name: "纯真库（无自动更新）", BuiltAt: r.qq.Built(), Informational: true})
	}
	return out
}
