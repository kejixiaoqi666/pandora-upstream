package service

import "github.com/aegispanel/aegis/internal/pkg/geoip"

// UseGeo 注入 GeoIP 解析器，用于访问明细与同源聚类的归属地与网络类型标注。
func (s *Service) UseGeo(r *geoip.Resolver) {
	s.geo = r
}

// registeredPlace 给注册 IP 标归属地，并判断是不是境外：国家不是中国大陆、香港、澳门就算境外（查不到归属地的不算）。
// 这只是观察线索：用户开着 VPN 注册很常见，所以不改风险等级、不自动处置，后台画像里标出来、由管理员结合别的线索判断。
func (s *Service) registeredPlace(ip string) (geo string, overseas bool) {
	if ip == "" {
		return "", false
	}
	loc := s.geo.Lookup(ip)
	switch loc.Country {
	case "", "中国", "香港", "澳门":
		return loc.Display, false
	}
	return loc.Display, true
}

func (s *Service) locate(ip string) (display, kind string) {
	loc := s.geo.Lookup(ip)
	return loc.Display, string(loc.Kind)
}
