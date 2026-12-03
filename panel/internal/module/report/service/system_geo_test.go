package service

import (
	"testing"
	"time"
)

type fakeGeoDBs []GeoDBVersion

func (f fakeGeoDBs) GeoDBVersions() []GeoDBVersion { return f }

func TestGeoDBComponent(t *testing.T) {
	now := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	cases := []struct {
		name    string
		dbs     GeoDBVersions
		state   string
		oldest  int
		wantMsg bool
	}{
		{"没接入", nil, StateUnknown, 0, true},
		{"一个库都没加载", fakeGeoDBs{}, StateUnknown, 0, true},
		{"都在 90 天内", fakeGeoDBs{{Name: "ip2region IPv4 库", BuiltAt: day(97 - 10)}, {Name: "DB-IP 城市库", BuiltAt: day(10)}}, StateOK, 87, false},
		{"恰好 90 天不告警", fakeGeoDBs{{Name: "a", BuiltAt: day(90)}}, StateOK, 90, false},
		{"一个超过 90 天", fakeGeoDBs{{Name: "纯真库", BuiltAt: day(91)}, {Name: "DB-IP 城市库", BuiltAt: day(5)}}, StateWarn, 91, true},
		{"只显示日期的库再旧也不告警", fakeGeoDBs{{Name: "纯真库", BuiltAt: day(800), Informational: true}, {Name: "DB-IP 城市库", BuiltAt: day(5)}}, StateOK, 5, false},
		{"读不到日期的库不告警也不算最旧", fakeGeoDBs{{Name: "x"}, {Name: "y", BuiltAt: day(3)}}, StateOK, 3, false},
	}
	for _, c := range cases {
		s := &Service{deps: Deps{GeoDBs: c.dbs}}
		got := s.geoDBComponent(now)
		if got.Key != "geo_db" || got.State != c.state || (got.Message != "") != c.wantMsg {
			t.Errorf("%s: key=%s state=%s msg=%q，期望 %s", c.name, got.Key, got.State, got.Message, c.state)
		}
		if c.dbs != nil && len(got.Metrics) > 0 && got.Metrics["oldest_days"] != c.oldest {
			t.Errorf("%s: oldest_days=%v，期望 %d", c.name, got.Metrics["oldest_days"], c.oldest)
		}
	}
}
