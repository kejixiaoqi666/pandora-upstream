package service

import (
	"testing"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/google/uuid"
)

func TestOverseasPick(t *testing.T) {
	geo := map[string]geoip.Location{
		"203.0.113.1": {Country: "美国", Display: "美国 加利福尼亚", Kind: geoip.KindDatacenter},
		"203.0.113.2": {Country: "中国", Display: "中国 广东 电信"},
		"203.0.113.3": {Country: "香港", Display: "香港"},
		"203.0.113.4": {Country: "日本", Display: "日本 东京"},
		"203.0.113.5": {Country: "新加坡", Display: "新加坡"},
	}
	locate := func(ip string) geoip.Location { return geo[ip] }
	now := time.Now()
	us, cn, hk, jp, shared, noIP, noGeo := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	regs := []auditsvc.Registration{
		{UserID: us, IP: "203.0.113.1", At: now, SameIP: 1},
		{UserID: cn, IP: "203.0.113.2", At: now.Add(-time.Minute), SameIP: 1},
		{UserID: hk, IP: "203.0.113.3", At: now.Add(-2 * time.Minute), SameIP: 1},
		{UserID: jp, IP: "203.0.113.4", At: now.Add(-3 * time.Minute), SameIP: auditsvc.SharedEgressRegistrations - 1},
		{UserID: shared, IP: "203.0.113.5", At: now.Add(-4 * time.Minute), SameIP: auditsvc.SharedEgressRegistrations},
		{UserID: noIP, At: now.Add(-5 * time.Minute)},
		{UserID: noGeo, IP: "203.0.113.9", At: now.Add(-6 * time.Minute)},
		// 同一账号的第二条注册审计不重复计
		{UserID: us, IP: "203.0.113.1", At: now.Add(-7 * time.Minute), SameIP: 1},
	}
	picked, sharedN, unknown := overseasPick(regs, locate)
	if len(picked) != 2 || picked[0].UserID != us || picked[1].UserID != jp {
		t.Fatalf("picked %+v", picked)
	}
	if picked[0].Geo != "美国 加利福尼亚" || picked[0].Kind != "datacenter" || picked[1].SameIP != auditsvc.SharedEgressRegistrations-1 {
		t.Fatalf("字段 %+v", picked)
	}
	if sharedN != 1 || unknown != 2 {
		t.Fatalf("shared=%d unknown=%d", sharedN, unknown)
	}

	picked[0].Converted = true
	picked = append(picked, OverseasSignup{Geo: "日本 大阪"})
	cs := overseasCountries(picked)
	if len(cs) != 2 || cs[0] != (OverseasCountry{Country: "日本", Accounts: 2}) || cs[1] != (OverseasCountry{Country: "美国", Accounts: 1, Converted: 1}) {
		t.Fatalf("countries %+v", cs)
	}
}

func TestOverseasWindow(t *testing.T) {
	s := &Service{now: func() time.Time { return time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC) }}
	w, since, err := s.overseasWindow("")
	if err != nil || w != OverseasWindow30d || !since.Equal(time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("缺省 %s %v %v", w, since, err)
	}
	if _, _, err := s.overseasWindow("24h"); codeOf(err) != errs.ValidationFailed || fieldsOf(err)["window"] == "" {
		t.Fatalf("24h 应 422: %v", err)
	}
}
