package service

import (
	"context"
	"encoding/json"
	"testing"
)

// 缺省值是待拍板清单的定案：改了这里要先确认产品规则改了。
func TestRetentionDefaultsAreTheDecidedValues(t *testing.T) {
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, &auditLog{})
	r, err := s.Retention(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		RetentionTrafficReports: 7, RetentionUserTrafficHourly: 8, RetentionUserTrafficDaily: 90, RetentionTrafficRollup: 400,
		RetentionFetchLog: 31, RetentionAccess: 90, RetentionProfile: 31, RetentionGuardEvents: 30, RetentionDefenseHourly: 30,
		RetentionGuardRollup: 400, RetentionDelivery: 90, RetentionMetrics: 31, RetentionAudit: 400, RetentionAuditSession: 90,
	}
	if len(r.Days) != len(want) {
		t.Fatalf("项数 %d want %d", len(r.Days), len(want))
	}
	for k, v := range want {
		if r.Get(k) != v {
			t.Fatalf("%s=%d want %d", k, r.Get(k), v)
		}
	}
	if r.WeeklyFullBackup {
		t.Fatal("每周全量备份缺省应关")
	}
	for _, it := range RetentionItems {
		if it.Default < it.Min || it.Default > it.Max {
			t.Fatalf("%s 缺省 %d 不在 [%d,%d]", it.Field, it.Default, it.Min, it.Max)
		}
	}
}

func TestSetRetentionValidatesAndAudits(t *testing.T) {
	ctx := context.Background()
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newService(st, fakeTx{}, nil, nil, al)

	bad := DefaultRetention()
	bad.Days[RetentionTrafficReports] = 2 // 下限 3
	assertFieldValidation(t, s.SetRetention(ctx, bad), "days."+RetentionTrafficReports)

	bad = DefaultRetention()
	bad.Days[RetentionUserTrafficHourly] = 40
	bad.Days[RetentionUserTrafficDaily] = 30
	assertFieldValidation(t, s.SetRetention(ctx, bad), "days."+RetentionUserTrafficHourly)

	bad = DefaultRetention()
	bad.Days[RetentionAudit] = 180
	bad.Days[RetentionAuditSession] = 200
	assertFieldValidation(t, s.SetRetention(ctx, bad), "days."+RetentionAuditSession)

	bad = DefaultRetention()
	delete(bad.Days, RetentionMetrics)
	assertFieldValidation(t, s.SetRetention(ctx, bad), "days."+RetentionMetrics)
	if len(al.entries) != 0 {
		t.Fatalf("校验失败不该写审计: %d", len(al.entries))
	}

	// 没变：不写不审计
	if err := s.SetRetention(ctx, DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 0 || len(st.kv) != 0 {
		t.Fatalf("没变也写了: audit=%d kv=%d", len(al.entries), len(st.kv))
	}

	v := DefaultRetention()
	v.Days[RetentionFetchLog] = 14
	v.WeeklyFullBackup = true
	if err := s.SetRetention(ctx, v); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 || len(st.kv) != 2 {
		t.Fatalf("只写改了的两个键: audit=%d kv=%d", len(al.entries), len(st.kv))
	}
	if string(st.kv[KeyBackupWeeklyFull]) != "true" || string(st.kv["retention.fetch_log_days"]) != "14" {
		t.Fatalf("库里的值 %s %s", st.kv[KeyBackupWeeklyFull], st.kv["retention.fetch_log_days"])
	}
	got, err := s.Retention(ctx)
	if err != nil || got.Get(RetentionFetchLog) != 14 || !got.WeeklyFullBackup {
		t.Fatalf("回读 %+v %v", got, err)
	}
}

// 库里的值被手工改坏（越界、类型不对）时按缺省值：保留期清理不因一行坏值停掉。
func TestRetentionBadStoredValueFallsBack(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{
		"retention.metrics_days": json.RawMessage(`1`),
		"retention.audit_days":   json.RawMessage(`"x"`),
		KeyBackupWeeklyFull:      json.RawMessage(`1`),
	}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	r, err := s.Retention(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Get(RetentionMetrics) != 31 || r.Get(RetentionAudit) != 400 || r.WeeklyFullBackup {
		t.Fatalf("应按缺省 %+v", r)
	}
}
