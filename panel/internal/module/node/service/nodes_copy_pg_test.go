package service

// 复制节点的 PG 集成测试。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// richSource 建一个带池、标签、倍率、时段倍率、流量上限与密钥的在役前节点（hysteria2，obfs 里有明文口令），并绑好服务器。
func (e *invEnv) richSource(t *testing.T, ctx context.Context, srvID uuid.UUID, name string) (AdminNode, uuid.UUID) {
	t.Helper()
	pool := e.pool(t, ctx, "active")
	rate := decimal.RequireFromString("1.50")
	limit := int64(500) << 30
	day := 7
	n, err := e.svc.CreateNode(ctx, NodeInput{
		Name: e.name(name), ServerID: &srvID, PoolIDs: []uuid.UUID{pool}, NodeType: "hysteria2",
		ServerHost: "203.0.113.10", ServerPort: 22301, ProtocolConfig: json.RawMessage(invHy2SecretField),
		TrafficRate: &rate, DisplayName: "大阪 01", CountryCode: "jp", SortOrder: 7,
		Tags: []string{"vip", "game"}, TrafficLimitBytes: &limit, TrafficResetDay: &day,
		TrafficRateSchedule: []RateRangeInput{{Start: "00:00", End: "06:00", Rate: decimal.RequireFromString("0.50")}},
	})
	if err != nil {
		t.Fatalf("建源节点: %v", err)
	}
	return n, pool
}

func TestCopyNodeCarriesConfigAndPicksPort(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "cp-src")
	src, pool := e.richSource(t, ctx, srv.ID, "cp-a")

	got, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == src.ID {
		t.Fatal("复制应产生新节点")
	}
	if want := src.Name + " 副本"; got.Name != want {
		t.Fatalf("自动取名 %q，期望 %q", got.Name, want)
	}
	if got.ServingStatus != NodeDraft {
		t.Fatalf("复制出来应是草稿，得到 %q", got.ServingStatus)
	}
	// 照 Xboard：留在原服务器、地址照抄、端口挑源端口往上第一个空的
	if got.ServerID == nil || *got.ServerID != srv.ID || got.ServerHost == nil || *got.ServerHost != "203.0.113.10" ||
		got.ServerPort == nil || *got.ServerPort != 22302 {
		t.Fatalf("应留在原服务器、地址照抄、端口 22302：%v %v %v", got.ServerID, got.ServerHost, got.ServerPort)
	}
	if len(got.PoolIDs) != 1 || got.PoolIDs[0] != pool {
		t.Fatalf("池应一并带上：%v", got.PoolIDs)
	}
	if got.NodeType == nil || *got.NodeType != "hysteria2" {
		t.Fatalf("协议类型：%v", got.NodeType)
	}
	if !got.TrafficRate.Equal(decimal.RequireFromString("1.5")) || got.SortOrder != 7 {
		t.Fatalf("倍率 %s 排序 %d", got.TrafficRate, got.SortOrder)
	}
	if got.DisplayName == nil || *got.DisplayName != "大阪 01" || got.CountryCode == nil || *got.CountryCode != "JP" {
		t.Fatalf("展示名 %v 国家 %v", got.DisplayName, got.CountryCode)
	}
	if strings.Join(got.Tags, ",") != "vip,game" {
		t.Fatalf("标签 %v", got.Tags)
	}
	if got.Traffic.LimitBytes == nil || *got.Traffic.LimitBytes != int64(500)<<30 || got.Traffic.ResetDay == nil || *got.Traffic.ResetDay != 7 {
		t.Fatalf("流量上限 %+v", got.Traffic)
	}
	if got.Traffic.UsedBytes != 0 || got.Traffic.ExceededAt != nil {
		t.Fatalf("本周期用量不应带过来：%+v", got.Traffic)
	}
	if len(got.RateSchedule) != 1 || got.RateSchedule[0].Start != "00:00" {
		t.Fatalf("时段倍率 %+v", got.RateSchedule)
	}
	if strings.Contains(string(got.ProtocolConfig), invHy2Secret) {
		t.Fatalf("回包不应含明文口令：%s", got.ProtocolConfig)
	}

	// 库里的协议配置与源节点逐字节一致（口令没有被抹掉，也没有被改写）
	srcCfg := invScalar[string](t, e, ctx, `SELECT protocol_config::text FROM nodes WHERE id = ?`, src.ID)
	dstCfg := invScalar[string](t, e, ctx, `SELECT protocol_config::text FROM nodes WHERE id = ?`, got.ID)
	if srcCfg != dstCfg || !strings.Contains(dstCfg, invHy2Secret) {
		t.Fatalf("协议配置应原样复制\n源：%s\n副：%s", srcCfg, dstCfg)
	}
	if listen := invScalar[*string](t, e, ctx, `SELECT listen_l4 FROM nodes WHERE id = ?`, got.ID); listen == nil || *listen != "udp" {
		t.Fatalf("绑了端口应有监听占位 udp：%v", listen)
	}

	// 再复制一次：22302 已被第一份占了，挑 22303
	again, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if again.ServerPort == nil || *again.ServerPort != 22303 {
		t.Fatalf("第二份应挑 22303：%v", again.ServerPort)
	}

	// 源节点原封不动
	after, err := e.svc.GetAdminNode(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.RowVersion != src.RowVersion || after.ServerID == nil || *after.ServerID != srv.ID {
		t.Fatalf("源节点被动了：%+v", after)
	}
}

// 源节点没绑服务器时副本也不绑。
func TestCopyUnboundNodeStaysUnbound(t *testing.T) {
	e, ctx := newInvEnv(t)
	src, err := e.svc.CreateNode(ctx, NodeInput{
		Name: e.name("cp-ub"), NodeType: "shadowsocks", ProtocolConfig: json.RawMessage(invSSConfig),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.ServerID != nil || got.ServerPort != nil || got.ServingStatus != NodeDraft {
		t.Fatalf("未绑源节点的副本应不绑、是草稿：%v %v %s", got.ServerID, got.ServerPort, got.ServingStatus)
	}
}

func TestCopyNodeNaming(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "cp-name")
	src := e.ssNode(t, ctx, srv.ID, "cp-n", 22310)

	first, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.CopyNode(ctx, src.ID, "  ")
	if err != nil {
		t.Fatal(err)
	}
	third, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != src.Name+" 副本" || second.Name != src.Name+" 副本 2" || third.Name != src.Name+" 副本 3" {
		t.Fatalf("取名依次应是 副本 / 副本 2 / 副本 3：%q %q %q", first.Name, second.Name, third.Name)
	}

	custom, err := e.svc.CopyNode(ctx, src.ID, e.name("手起名"))
	if err != nil {
		t.Fatal(err)
	}
	if custom.Name != e.name("手起名") {
		t.Fatalf("给了名字就原样用：%q", custom.Name)
	}
	err = e.invSavepoint(t, ctx, func() error {
		_, err := e.svc.CopyNode(ctx, src.ID, custom.Name)
		return err
	})
	if ee := invWantCode(t, err, errs.Conflict); ee.Fields["name"] == "" {
		t.Fatalf("手起的名字重名应标 name：%v", ee.Fields)
	}
}

func TestCopyNodeRefusals(t *testing.T) {
	e, ctx := newInvEnv(t)
	_, err := e.svc.CopyNode(ctx, uuid.New(), "")
	_ = invWantCode(t, err, errs.NotFound)

	// 还没配协议的节点（迁移前的存量草稿）没有可复制的内容
	srv := e.server(t, ctx, "cp-ref")
	src := e.ssNode(t, ctx, srv.ID, "cp-bare", 22320)
	if err := e.exec(ctx, `UPDATE nodes SET node_type = NULL, protocol_schema_version = 0 WHERE id = ?`, src.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.CopyNode(ctx, src.ID, "")
	_ = invWantCode(t, err, errs.Conflict)
}

func TestCopyNodeAuditAndEpoch(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.server(t, ctx, "cp-aud")
	src := e.ssNode(t, ctx, srv.ID, "cp-au", 22330)
	got, err := e.svc.CopyNode(ctx, src.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	from := invScalar[string](t, e, ctx,
		`SELECT data->>'copied_from' FROM audit_events WHERE action = 'node.create' AND resource_id = ?`, got.ID)
	if from != src.ID.String() {
		t.Fatalf("审计应记来源节点：%q", from)
	}
	if strings.Contains(invScalar[string](t, e, ctx,
		`SELECT data::text FROM audit_events WHERE action = 'node.create' AND resource_id = ?`, got.ID), "aes-256-gcm") {
		t.Fatal("审计不应带协议配置")
	}
}

func TestNodeCopyNameTruncatesLongBase(t *testing.T) {
	base := strings.Repeat("长", nodeNameMax)
	for n, want := range map[int]string{1: " 副本", 2: " 副本 2", 12: " 副本 12"} {
		got := nodeCopyName(base, n)
		if r := []rune(got); len(r) != nodeNameMax {
			t.Fatalf("第 %d 个候选长 %d，期望 %d：%q", n, len(r), nodeNameMax, got)
		}
		if !strings.HasSuffix(got, want) {
			t.Fatalf("第 %d 个候选应以 %q 结尾：%q", n, want, got)
		}
	}
	if got := nodeCopyName("短", 1); got != "短 副本" {
		t.Fatalf("短名不截断：%q", got)
	}
}
