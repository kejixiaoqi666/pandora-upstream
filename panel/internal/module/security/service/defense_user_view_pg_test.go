package service

// 用户详情的防御视图（defense_user_view.go）的 PostgreSQL 集成测试：
// 用真实的上报入库造来源信号，再建一条真实的 L4 规则，检查「按 IP 给出的事实」是否齐全。

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
)

// userDefenseEnv 造数据：两台有上报的服务器 + 一个能创建规则的管理员上下文。
func userDefenseEnv(t *testing.T) (*Service, *trafficEnv, context.Context) {
	t.Helper()
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	return svc, e, ctx
}

func ingestUserDefense(t *testing.T, svc *Service, ctx context.Context, server uuid.UUID, seq uint64, now time.Time, bs ...DefenseBucket) {
	t.Helper()
	r := DefenseReport{BootID: "u1", BatchSeq: seq, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Buckets: bs, Stats: DefenseStats{Mode: "enforce"}}
	if err := svc.IngestDefense(ctx, server, r); err != nil {
		t.Fatal(err)
	}
}

func TestUserDefensePG(t *testing.T) {
	svc, e, ctx := userDefenseEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	now := svc.now()

	// 203.0.113.10：多端口 + 探测，分数应当不低
	var wide []DefenseBucket
	for i := 0; i < 6; i++ {
		wide = append(wide, profBucket(now, "203.0.113.10", 1, 30, fmt.Sprintf("n%d", i), false))
	}
	wide = append(wide, profBucket(now, "203.0.113.10", 9, 4, "n0", false))
	ingestUserDefense(t, svc, ctx, s1, 1, now, wide...)
	// 203.0.113.20：认证成功过，分数被拉低
	ingestUserDefense(t, svc, ctx, s1, 2, now,
		profBucket(now, "203.0.113.20", 1, 3, "n0", false), profBucket(now, "203.0.113.20", 6, 1, "n0", true))
	// 2001:db8:1:2::：IPv6 取 /64
	ingestUserDefense(t, svc, ctx, s1, 3, now, profBucket(now, "2001:db8:1:2::", 2, 5, "n0", false))

	// 一条真实的 L4 规则盖住 .10
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.10", Level: DefenseLevelTemp, TTL: time.Hour, Note: "测试封禁"}); err != nil {
		t.Fatal(err)
	}

	view := svc.UserDefense(ctx, []string{
		"203.0.113.10", "203.0.113.20", "2001:db8:1:2:aaaa::1", "203.0.113.10", "not-an-ip", "203.0.113.99",
	})
	if len(view.Sources) != 4 {
		t.Fatalf("去重、跳过非法地址后应有 4 个来源：%+v", view.Sources)
	}
	byKey := map[string]UserDefenseSource{}
	for _, s := range view.Sources {
		byKey[s.Source] = s
	}
	blocked, ok := byKey["203.0.113.10"]
	if !ok {
		t.Fatalf("被封的来源要在：%+v", byKey)
	}
	if !blocked.Blocked || blocked.Level != DefenseLevelTemp || blocked.RuleExpiresAt == nil {
		t.Fatalf("规则应算到这个来源上：%+v", blocked)
	}
	if _, err := time.Parse(time.RFC3339, *blocked.RuleExpiresAt); err != nil {
		t.Fatalf("到期时间应是 RFC3339：%v", err)
	}
	if blocked.Risk == nil || blocked.Risk.Score <= 0 {
		t.Fatalf("应带画像：%+v", blocked.Risk)
	}
	if blocked.Events == 0 || blocked.LastSeen == "" {
		t.Fatalf("事件合计与最近一次出现要有：%+v", blocked)
	}

	// IPv6 的 /64 来源键：同一 /64 里换个地址也落到同一行
	v6 := byKey["2001:db8:1:2::/64"]
	if v6.Events == 0 || v6.Risk == nil {
		t.Fatalf("IPv6 /64 来源要能读到信号：%+v", v6)
	}

	// 认证成功过的来源分数更低；没有信号的来源 0 分、没封禁
	if authed := byKey["203.0.113.20"]; authed.Risk == nil || authed.Risk.Score >= blocked.Risk.Score {
		t.Fatalf("认证成功过应降分：%+v vs %+v", authed.Risk, blocked.Risk)
	}
	idle := byKey["203.0.113.99"]
	if idle.Risk == nil || idle.Risk.Score != 0 || idle.Events != 0 || idle.LastSeen != "" || idle.Blocked {
		t.Fatalf("没有任何信号：%+v", idle)
	}

	// 汇总：最坏档、被封数；被封的排第一
	if view.Blocked != 1 {
		t.Fatalf("被封数：%d", view.Blocked)
	}
	if view.Worst != string(blocked.Risk.Band) && view.Worst != string(defprofile.BandSevere) && view.Worst != string(defprofile.BandHigh) {
		t.Fatalf("最坏档不该是空的：%q", view.Worst)
	}
	if view.Sources[0].Source != "203.0.113.10" {
		t.Fatalf("被封的排最前：%+v", view.Sources[0])
	}
}

// 读不到画像/规则/事件时按「没有数据」处理，不报错：防御是用户详情的辅助信息。
func TestUserDefenseDegradesQuietlyPG(t *testing.T) {
	svc, _, ctx := userDefenseEnv(t)
	view := svc.UserDefense(ctx, nil)
	if len(view.Sources) != 0 || view.Worst != "" || view.Blocked != 0 {
		t.Fatalf("空输入应是空视图：%+v", view)
	}
	// 库是干净的：每个来源仍有一行，只是没有信号
	one := svc.UserDefense(ctx, []string{"203.0.113.77"})
	if len(one.Sources) != 1 {
		t.Fatalf("有一个来源就该有一行：%+v", one)
	}
	if one.Sources[0].Source != "203.0.113.77" || one.Sources[0].Blocked || one.Sources[0].Events != 0 {
		t.Fatalf("干净来源：%+v", one.Sources[0])
	}
	if one.Sources[0].Class.Kind == "" {
		t.Fatalf("归类即使查不到 ASN 也应有 kind：%+v", one.Sources[0].Class)
	}
}

// 一次最多处理 UserDefenseMaxIPs 个来源；IPv4 映射到 IPv6 的写法要归一成 IPv4。
func TestUserDefenseNormalizesAndCapsPG(t *testing.T) {
	svc, _, ctx := userDefenseEnv(t)
	var in []string
	for i := 0; i < UserDefenseMaxIPs+20; i++ {
		in = append(in, fmt.Sprintf("198.51.%d.%d", i/250, i%250+1))
	}
	if got := svc.UserDefense(ctx, in); len(got.Sources) != UserDefenseMaxIPs {
		t.Fatalf("应截到 %d：%d", UserDefenseMaxIPs, len(got.Sources))
	}
	// ::ffff:203.0.113.10 与 203.0.113.10 是同一个来源
	v := svc.UserDefense(ctx, []string{"::ffff:203.0.113.10", "203.0.113.10"})
	if len(v.Sources) != 1 || v.Sources[0].Source != "203.0.113.10" {
		t.Fatalf("IPv4-mapped 要归一：%+v", v.Sources)
	}
	// IPv6 的不同地址落到同一个 /64 键
	v6 := svc.UserDefense(ctx, []string{"2001:db8:9:9::1", "2001:db8:9:9:ffff::2"})
	if len(v6.Sources) != 1 || v6.Sources[0].Source != "2001:db8:9:9::/64" {
		t.Fatalf("IPv6 按 /64 归并：%+v", v6.Sources)
	}
	if _, err := netip.ParsePrefix(v6.Sources[0].Source); err != nil {
		t.Fatalf("来源键应是合法前缀：%v", err)
	}
}
