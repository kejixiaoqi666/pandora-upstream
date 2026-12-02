package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// goodToken 是测试里那份有效订阅的令牌（虚构）。
const goodToken = "good-token-" + "0123456789abcdef"

type blockSubs struct {
	valid map[string]BlockedSub
	calls int
}

func (b *blockSubs) BlockedTokenOwner(_ context.Context, h string) (BlockedSub, bool, error) {
	b.calls++
	s, ok := b.valid[h]
	return s, ok, nil
}

func (b *blockSubs) TokenOwners(_ context.Context, hs []string) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	for _, h := range hs {
		if s, ok := b.valid[h]; ok {
			out[h] = s.UserID
		}
	}
	return out, nil
}

func (b *blockSubs) TokenHashesByUsers(_ context.Context, ids []uuid.UUID) ([]string, error) {
	var out []string
	for h, s := range b.valid {
		for _, id := range ids {
			if s.UserID == id {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

type blockDir map[uuid.UUID]string

func (d blockDir) Emails(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		out[id] = d[id]
	}
	return out, nil
}

func (blockDir) IDsByEmail(context.Context, string, int) ([]uuid.UUID, error) { return nil, nil }

func blockReportService(t *testing.T, enabled bool, mode string) (*Service, *fakeAlerter, *blockSubs, uuid.UUID) {
	t.Helper()
	s := newTestService(mode, 0, nil, rule(KindIP, ActionDeny, ScopeSubscription, "203.0.113.9"))
	snap := buildSnapshot(model.Settings{Mode: mode, BlockReport: enabled}, []model.Rule{rule(KindIP, ActionDeny, ScopeSubscription, "203.0.113.9")})
	s.snap.Store(snap)
	mr := miniredis.RunT(t)
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	al := &fakeAlerter{}
	s.UseAlerter(al)
	uid := uuid.MustParse("0190f0f0-0000-7000-8000-000000000001")
	subs := &blockSubs{valid: map[string]BlockedSub{TokenHash(goodToken): {
		UserID: uid, PlanName: "标准版", PeriodEnd: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), RemainingBytes: 5 << 30,
	}}}
	s.UseBlockedSubs(subs)
	s.dir = blockDir{uid: "kevin@example.com"}
	return s, al, subs, uid
}

func TestBlockReportSentOnceForValidToken(t *testing.T) {
	s, al, _, uid := blockReportService(t, true, ModeEnforce)
	ctx := context.Background()
	for range 3 {
		if got := s.Check(ctx, ScopeSubscription, "203.0.113.9", "clash-verge/v2.5.8", goodToken); got != DecisionBlock {
			t.Fatalf("应被名单拦下，得到 %s", got)
		}
		s.processBlockReports(ctx)
	}
	if len(al.got) != 1 {
		t.Fatalf("同一令牌同一来源只报一次，得到 %d 条", len(al.got))
	}
	a := al.got[0]
	if a.Trace != "account="+uid.String() || a.Severity != AlertWarn || !strings.Contains(a.Server, "IP 黑名单") {
		t.Fatalf("报告字段不对: %+v", a)
	}
	for _, want := range []string{"ke***@example.com", "标准版", "剩 5.0 GB", "到期 2026-12-20", "203.0.113.9", "clash-verge/v2.5.8"} {
		if !strings.Contains(a.Detail, want) {
			t.Fatalf("正文缺 %q: %s", want, a.Detail)
		}
	}
	if strings.Contains(a.Detail, "good-token") || strings.Contains(a.Detail, "kevin@") {
		t.Fatalf("正文不能带令牌或完整邮箱: %s", a.Detail)
	}
}

func TestBlockReportSkips(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		enabled      bool
		mode, ip, tk string
	}{
		{"开关关着", false, ModeEnforce, "203.0.113.9", goodToken},
		{"只记录模式不算拦下", true, ModeMonitor, "203.0.113.9", goodToken},
		{"令牌无效", true, ModeEnforce, "203.0.113.9", "bad-token-0123456789"},
		{"没被拦", true, ModeEnforce, "198.51.100.1", goodToken},
	}
	for _, c := range cases {
		s, al, _, _ := blockReportService(t, c.enabled, c.mode)
		s.Check(ctx, ScopeSubscription, c.ip, "clash-verge/v2.5.8", c.tk)
		s.processBlockReports(ctx)
		if len(al.got) != 0 {
			t.Fatalf("%s：不该出报告，得到 %+v", c.name, al.got)
		}
	}
}

// 被拦的扫描器用随机令牌刷：一趟最多查 blockReportBatch 个，其余丢掉，库不会被打满。
func TestBlockReportBatchCap(t *testing.T) {
	s, _, subs, _ := blockReportService(t, true, ModeEnforce)
	ctx := context.Background()
	for i := range 100 {
		s.Check(ctx, ScopeSubscription, "203.0.113.9", "x", "random-token-"+strings.Repeat("a", i+8))
	}
	s.processBlockReports(ctx)
	if subs.calls != blockReportBatch {
		t.Fatalf("一趟应只查 %d 个，查了 %d 个", blockReportBatch, subs.calls)
	}
	if len(s.blockHits) != 0 {
		t.Fatal("这趟之外的应丢掉，不留到下一趟")
	}
}

func TestBlockVerdict(t *testing.T) {
	isp := ipintel.Class{Kind: ipintel.KindISP}
	dc := ipintel.Class{Kind: ipintel.KindDatacenter}
	if v, _ := blockVerdict(blockReportInput{class: isp, radarOK: true, radar: radar{otherOK: 3}}, 0); v != "疑似误拦正常用户" {
		t.Fatalf("家宽且别处正常在用：%s", v)
	}
	if v, _ := blockVerdict(blockReportInput{class: dc, radarOK: true, radar: radar{otherOK: 3}}, 40); v != "疑似订阅外泄或被转卖" {
		t.Fatalf("机房来源：%s", v)
	}
	if v, _ := blockVerdict(blockReportInput{class: isp, distinctIPs: 12}, 40); v != "疑似订阅外泄或被转卖" {
		t.Fatalf("来源很多：%s", v)
	}
	if v, _ := blockVerdict(blockReportInput{class: isp}, 0); v != "已拦下" {
		t.Fatalf("没别的线索：%s", v)
	}
}

func TestRadarOf(t *testing.T) {
	at := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	r := radarOf([]FetchRow{
		{At: at, IP: "198.51.100.1", Result: "ok"},
		{At: at.Add(time.Hour), IP: "198.51.100.1", Result: "ok"},
		{At: at, IP: "203.0.113.9", Result: "ok"},
		{At: at, IP: "203.0.113.9", Result: "rate_limited"},
	}, "203.0.113.9")
	if r.pulls != 3 || r.failures != 1 || r.ips != 2 || r.otherOK != 2 || !r.lastOK.Equal(at.Add(time.Hour)) {
		t.Fatalf("雷达不对: %+v", r)
	}
}

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{"kevin@example.com": "ke***@example.com", "a@example.com": "a***@example.com", "": "（取不到邮箱）"} {
		if got := maskEmail(in); got != want {
			t.Fatalf("%q → %q，应为 %q", in, got, want)
		}
	}
}
