package service

// IngestTraffic 的 PostgreSQL 集成测试：留档、折算、名单外与不合规、重放、冲突、小时汇总。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/dbbackup"
)

// trafficFixture 是一台服务器 S 上的 N1（倍率 1.00）、N2（倍率 1.50），另一台服务器上的 NX，两份订阅 A、B。
// 名单含 (N1,A)、(N2,A)、(N1,B)，不含 (N2,B)。
type trafficFixture struct {
	server, n1, n2, nx uuid.UUID
	subA, subB         uuid.UUID
	uidA, uidB         int64
	members            fakeMembers
}

func newTrafficFixture(t *testing.T, ctx context.Context, e *trafficEnv) trafficFixture {
	t.Helper()
	var f trafficFixture
	f.server = seedTrafficServer(t, ctx, e)
	other := seedTrafficServer(t, ctx, e)
	f.n1 = seedTrafficNode(t, ctx, e, &f.server, "1.00")
	f.n2 = seedTrafficNode(t, ctx, e, &f.server, "1.50")
	f.nx = seedTrafficNode(t, ctx, e, &other, "1.00")
	f.subA, f.uidA = seedTrafficSub(t, ctx, e)
	f.subB, f.uidB = seedTrafficSub(t, ctx, e)
	f.members = fakeMembers{{f.n1, f.uidA}: true, {f.n2, f.uidA}: true, {f.n1, f.uidB}: true}
	return f
}

// mixedReport 覆盖入账、折算、名单外、别的服务器、uid 非正、超上限。
func (f trafficFixture) mixedReport(id string) TrafficReport {
	return TrafficReport{ReportID: id, Entries: []TrafficEntry{
		{NodeID: f.n1, UID: f.uidA, Upload: 100, Download: 200},
		{NodeID: f.n2, UID: f.uidA, Upload: 1, Download: 2},
		{NodeID: f.n2, UID: f.uidB, Upload: 10, Download: 0},
		{NodeID: f.nx, UID: f.uidA, Upload: 5, Download: 5},
		{NodeID: f.n1, UID: 0, Upload: 1, Download: 1},
		{NodeID: f.n1, UID: f.uidB, Upload: 30_000_000_000 + 1, Download: 0}, // 超过 usage 的单条上限（30 GB）
	}}
}

// nodeHour 读一个节点当前整点的上下行与计费（没有行三项都是 -1）。
func nodeHour(t *testing.T, ctx context.Context, e *trafficEnv, nodeID uuid.UUID, hour time.Time) (up, down, billed int64) {
	t.Helper()
	up, down, billed = -1, -1, -1
	_ = e.row(ctx, `SELECT upload_bytes, download_bytes, billed_bytes FROM node_traffic_hourly WHERE node_id = ? AND hour_start = ?`,
		nodeID, hour).Scan(&up, &down, &billed)
	return
}

func userHourBilled(t *testing.T, ctx context.Context, e *trafficEnv, nodeID, subID uuid.UUID, hour time.Time) int64 {
	t.Helper()
	var billed int64 = -1
	_ = e.row(ctx, `SELECT billed_bytes FROM node_user_traffic_hourly WHERE node_id = ? AND subscription_id = ? AND hour_start = ?`,
		nodeID, subID, hour).Scan(&billed)
	return billed
}

func TestIngestTrafficChargesAndArchivesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	hour := e.hour

	if err := e.svc.IngestTraffic(ctx, f.server, f.mixedReport("r-1"), f.members); err != nil {
		t.Fatalf("IngestTraffic: %v", err)
	}

	var entries, invalid, unlisted, up, down int64
	if err := e.row(ctx, `SELECT entry_count, invalid_count, unlisted_count, upload_bytes, download_bytes
		FROM node_traffic_reports WHERE server_id = ? AND report_id = 'r-1'`, f.server).Scan(&entries, &invalid, &unlisted, &up, &down); err != nil {
		t.Fatal(err)
	}
	if entries != 6 || invalid != 3 || unlisted != 1 || up != 111 || down != 202 {
		t.Fatalf("留档计数 entries=%d invalid=%d unlisted=%d up=%d down=%d", entries, invalid, unlisted, up, down)
	}

	if e.charger.callCount() != 1 {
		t.Fatalf("应扣量 1 次，得 %d", e.charger.callCount())
	}
	got := map[int64]int64{}
	for _, c := range e.charger.calls[0] {
		if c.UID == f.uidB {
			t.Fatalf("名单外与不合规的 B 不该扣：%v", e.charger.calls[0])
		}
		got[c.UID] += c.Bytes
	}
	if got[f.uidA] != 300+4 {
		t.Fatalf("A 应扣 300 + 4（3 字节 × 1.5 截断），得 %d", got[f.uidA])
	}

	if u, d, b := nodeHour(t, ctx, e, f.n1, hour); u != 100 || d != 200 || b != 300 {
		t.Fatalf("N1 小时汇总 %d/%d/%d", u, d, b)
	}
	if u, d, b := nodeHour(t, ctx, e, f.n2, hour); u != 11 || d != 2 || b != 4 {
		t.Fatalf("N2 小时汇总 %d/%d/%d（名单外的字节计入实际流量，不计费）", u, d, b)
	}
	if u, _, _ := nodeHour(t, ctx, e, f.nx, hour); u != -1 {
		t.Fatal("别的服务器的节点不该有汇总")
	}
	if b := userHourBilled(t, ctx, e, f.n1, f.subA, hour); b != 300 {
		t.Fatalf("(N1,A) billed %d", b)
	}
	if b := userHourBilled(t, ctx, e, f.n2, f.subA, hour); b != 4 {
		t.Fatalf("(N2,A) billed %d", b)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_user_traffic_hourly WHERE subscription_id = ?`, f.subB); n != 0 {
		t.Fatalf("B 不该有用户小时行，得 %d", n)
	}

	// 同一编号、同样内容（换了顺序）重放：不再扣、不再累加
	r := f.mixedReport("r-1")
	r.Entries[0], r.Entries[5] = r.Entries[5], r.Entries[0]
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err != nil {
		t.Fatalf("重放: %v", err)
	}
	if e.charger.callCount() != 1 {
		t.Fatalf("重放不该再扣量，扣了 %d 次", e.charger.callCount())
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_traffic_reports WHERE server_id = ?`, f.server); n != 1 {
		t.Fatalf("留档应仍是 1 行，得 %d", n)
	}
	if _, _, b := nodeHour(t, ctx, e, f.n1, hour); b != 300 {
		t.Fatalf("重放不该累加小时汇总，得 %d", b)
	}

	// 同一编号、内容不同：冲突，不入账（不出 SQL 错误，事务仍可用）
	r = f.mixedReport("r-1")
	r.Entries[0].Download++
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); !errors.Is(err, usagesvc.ErrTrafficReportConflict) {
		t.Fatalf("内容不同应报冲突，得 %v", err)
	}
	if e.charger.callCount() != 1 {
		t.Fatal("冲突不该扣量")
	}
}

// 只用每天的核心备份恢复后，节点重发确认丢失的上报不能再扣一次（B1f 阻塞 1，宁少扣不多扣）。
// 恢复的效果按备份的真实口径模拟：dbbackup.TelemetryTables 里的表只备结构，恢复后是空的，所以把这些表里
// 属于这台服务器（server_id）或它的节点（node_id）的行都删掉；扣量记在假扣量器里，代表核心里已扣的配额。
// 去重记录要是只在只备结构的表里，这里就会扣第二次。
func TestIngestTrafficReplayAfterCoreRestorePG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	if err := e.svc.IngestTraffic(ctx, f.server, f.mixedReport("r-restore"), f.members); err != nil {
		t.Fatalf("首报: %v", err)
	}
	if e.charger.callCount() != 1 {
		t.Fatalf("首报应扣量 1 次，得 %d", e.charger.callCount())
	}

	// 「恢复核心备份」：清空只备结构的表里与这台服务器有关的行（绕开只追加表的守卫，用完复原）
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = replica`)
	cleared := 0
	for _, table := range dbbackup.TelemetryTables {
		for _, col := range []string{"server_id", "node_id"} {
			if e.count(t, ctx, `SELECT count(*) FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = ? AND column_name = ?`, table, col) == 0 {
				continue
			}
			e.mustExec(t, ctx, `DELETE FROM `+table+` WHERE `+col+` = ? OR `+col+` IN (SELECT id FROM nodes WHERE server_id = ?)`,
				f.server, f.server)
			cleared++
		}
	}
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = origin`)
	if cleared == 0 {
		t.Fatal("没清到任何只备结构的表，模拟不成立")
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_traffic_reports WHERE server_id = ?`, f.server); n != 0 {
		t.Fatalf("留档表只备结构，恢复后应是空的，得 %d", n)
	}

	// 节点重发同一份（同一 report_id、同样内容）：重放，不再扣
	if err := e.svc.IngestTraffic(ctx, f.server, f.mixedReport("r-restore"), f.members); err != nil {
		t.Fatalf("恢复后重放: %v", err)
	}
	if e.charger.callCount() != 1 {
		t.Fatalf("恢复核心备份后重放同一份上报又扣了量：共扣 %d 次", e.charger.callCount())
	}
}

// 去重键过了 3 天被清、留档行还在时（第 4 天）同一编号再来：判定按留档里原件的摘要，不按这一次刚写进去的键。
// 同内容判重放、不扣，也不能因为留档表撞号报 SQL 错；不同内容判冲突、不扣，整笔回滚，刚写的键一起撤掉；
// 之后原内容再来仍判重放。留档不在时才按键的摘要判。原先按刚插进去的键比摘要，永远相等：不同内容也被当成重放。
// 真提交：整例回滚的事务里看不出「冲突后新键还留着」（之后的原件仍能借留档优先判成重放），事务边界改坏也照样绿。
func TestIngestTrafficAfterKeyExpiredPG(t *testing.T) {
	e, ctx := newTrafficCommitEnv(t)
	f := newTrafficFixture(t, ctx, e)
	const id = "r-d4"
	// 绕开只追加表的守卫删一行（多条语句一次发出是一个隐式事务，SET LOCAL 只在里面生效）
	purge := func(table string) {
		e.mustExec(t, ctx, fmt.Sprintf(`SET LOCAL session_replication_role = replica;
			DELETE FROM %s WHERE server_id = '%s' AND report_id = '%s'`, table, f.server, id))
	}
	keys := func() int64 {
		return e.count(t, ctx, `SELECT count(*) FROM node_traffic_report_keys WHERE server_id = ? AND report_id = ?`, f.server, id)
	}
	ingest := func(r TrafficReport) error { return e.svc.IngestTraffic(ctx, f.server, r, f.members) }
	changed := f.mixedReport(id)
	changed.Entries[0].Download++

	if err := ingest(f.mixedReport(id)); err != nil {
		t.Fatalf("首报: %v", err)
	}

	purge("node_traffic_report_keys") // 去重键过期被清
	if err := ingest(f.mixedReport(id)); err != nil {
		t.Fatalf("第 4 天同内容应判重放：%v", err)
	}
	if keys() != 1 {
		t.Fatal("第 4 天同内容判重放后应留下去重键（之后的重发靠它认）")
	}

	purge("node_traffic_report_keys")
	if err := ingest(changed); !errors.Is(err, usagesvc.ErrTrafficReportConflict) {
		t.Fatalf("第 4 天不同内容应判冲突，得 %v", err)
	}
	if n := keys(); n != 0 {
		t.Fatalf("冲突应整笔回滚，刚写的去重键不该留下，得 %d 条", n)
	}
	if err := ingest(f.mixedReport(id)); err != nil {
		t.Fatalf("冲突之后原内容再来应判重放：%v", err)
	}

	// 留档不在（只恢复过核心备份）：按去重键里的摘要判
	purge("node_traffic_reports")
	if err := ingest(changed); !errors.Is(err, usagesvc.ErrTrafficReportConflict) {
		t.Fatalf("留档不在时不同内容应按键的摘要判冲突，得 %v", err)
	}
	if err := ingest(f.mixedReport(id)); err != nil {
		t.Fatalf("留档不在时原内容应按键的摘要判重放：%v", err)
	}
	if n := e.charger.callCount(); n != 1 {
		t.Fatalf("只有首报该扣量，共扣 %d 次", n)
	}
}

func TestIngestTrafficInvalidReportIDPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	if err := e.svc.IngestTraffic(ctx, f.server, f.mixedReport("bad id"), f.members); !errors.Is(err, usagesvc.ErrTrafficReportInvalid) {
		t.Fatalf("编号不合规应报错，得 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_traffic_reports WHERE server_id = ?`, f.server); n != 0 {
		t.Fatalf("不该留档，得 %d", n)
	}
}

func TestIngestTrafficHourlyAccumulatesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	hour := e.hour
	for _, id := range []string{"a-1", "a-2"} {
		r := TrafficReport{ReportID: id, Entries: []TrafficEntry{{NodeID: f.n1, UID: f.uidA, Upload: 4, Download: 6}}}
		if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if u, d, b := nodeHour(t, ctx, e, f.n1, hour); u != 8 || d != 12 || b != 20 {
		t.Fatalf("两份上报应累加：%d/%d/%d", u, d, b)
	}
	if b := userHourBilled(t, ctx, e, f.n1, f.subA, hour); b != 20 {
		t.Fatalf("用户小时行应累加，得 %d", b)
	}
}

func TestIngestTrafficZeroRateNotBilledPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	free := seedTrafficNode(t, ctx, e, &f.server, "0")
	f.members[memberKey{free, f.uidA}] = true
	r := TrafficReport{ReportID: "z-1", Entries: []TrafficEntry{{NodeID: free, UID: f.uidA, Upload: 500, Download: 500}}}
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err != nil {
		t.Fatal(err)
	}
	if c := e.charger.calls[0]; len(c) != 1 || c[0].Bytes != 0 {
		t.Fatalf("0 倍率应计 0 字节（仍给出 uid 以记用户小时行）：%v", c)
	}
	hour := e.hour
	if u, _, b := nodeHour(t, ctx, e, free, hour); u != 500 || b != 0 {
		t.Fatalf("0 倍率节点 %d/%d", u, b)
	}
}
