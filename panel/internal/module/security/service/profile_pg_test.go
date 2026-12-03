package service

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func (f *fakeBehavior) FetchByIP(_ context.Context, ip string, _ time.Time, _ int) ([]FetchRow, error) {
	var out []FetchRow
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].IP == ip {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func (f *fakeBehavior) FetchByUser(_ context.Context, id uuid.UUID, _ time.Time, _ int) ([]FetchRow, error) {
	var out []FetchRow
	for i := len(f.rows) - 1; i >= 0; i-- {
		if f.rows[i].UserID != nil && *f.rows[i].UserID == id {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func (d fakeDir) IDsByEmail(_ context.Context, q string, _ int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for id, e := range d.emails {
		if strings.Contains(e, q) {
			out = append(out, id)
		}
	}
	return out, nil
}

func TestProfilesAndSearch(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("profile@example.test")
	v := e.user("other@example.test")
	e.src.rows = leakyRows(u, e.svc.clock())
	e.src.rows = append(e.src.rows, FetchRow{At: e.svc.clock().Add(-time.Hour), IP: "198.51.100.10", UserAgent: "clash", Family: "clash", Result: "ok", UserID: &v})
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}

	e.svc.UseOwner(fakeOwner{})
	e.svc.UseGeo(fakeGeo{})
	ip, err := e.svc.IPProfileOf(e.ctx, "198.51.100.10")
	if err != nil || ip.Pulls != 2 || len(ip.Accounts) != 2 || ip.Net.ASN != 64510 {
		t.Fatalf("IP 画像：%+v %v", ip, err)
	}
	if ip.Owner != "示例单位" {
		t.Fatalf("归属单位应来自注入的查询：%q", ip.Owner)
	}
	if ip.Geo.Country != "示例国" || ip.Geo.City != "示例城" || ip.Geo.Display != "示例国 示例城" {
		t.Fatalf("归属地应来自注入的查询：%+v", ip.Geo)
	}
	if len(ip.GatewayHistory) != 0 {
		t.Fatalf("没有网关历史夹具时不应凭空出现：%+v", ip.GatewayHistory)
	}
	foundVerdict := false
	for _, a := range ip.Accounts {
		if a.UserID == u && a.Verdict != "" {
			foundVerdict = true
		}
	}
	if !foundVerdict {
		t.Fatalf("同一个 IP 上被标记的账号应带判定：%+v", ip.Accounts)
	}
	if _, err := e.svc.IPProfileOf(e.ctx, "not-an-ip"); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("非法 IP 应报校验错误：%v", err)
	}

	acc, err := e.svc.AccountProfileOf(e.ctx, u)
	if err != nil || acc.Email != "profile@example.test" || acc.Verdict == nil || len(acc.IPs) != 9 || len(acc.Recent) == 0 {
		t.Fatalf("账号画像：%+v %v", acc, err)
	}

	hits, err := e.svc.Search(e.ctx, "198.51.100.10")
	if err != nil || len(hits) != 1 || hits[0].Kind != "ip" {
		t.Fatalf("搜索 IP：%+v %v", hits, err)
	}
	hits, err = e.svc.Search(e.ctx, "profile@")
	if err != nil || len(hits) != 1 || hits[0].Kind != "account" || hits[0].Key != u.String() {
		t.Fatalf("搜索邮箱：%+v %v", hits, err)
	}
	if _, err := e.svc.Search(e.ctx, "x"); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("太短应报校验错误：%v", err)
	}
}

// fakeGeo 给 198.51.100.10 返回固定归属地，其余查不到。
type fakeGeo struct{}

func (fakeGeo) Lookup(a netip.Addr) GeoView {
	if a == netip.MustParseAddr("198.51.100.10") {
		return GeoView{Country: "示例国", City: "示例城", Display: "示例国 示例城"}
	}
	return GeoView{}
}

// fakeOwner 给 198.51.100.x 返回一个固定单位，其余查不到。
type fakeOwner struct{}

func (fakeOwner) Lookup(a netip.Addr) string {
	if a == netip.MustParseAddr("198.51.100.10") {
		return "示例单位"
	}
	return ""
}
