package service

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

func TestCleanText(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name string
		in   string
		max  int
		want *string
	}{
		{"空串", "", 10, nil},
		{"全空白", "  \t\n  ", 10, nil},
		{"去首尾空白", "  hello  ", 10, ptr("hello")},
		{"去 NUL", "a\x00b", 10, ptr("ab")},
		{"非法 UTF-8", "\xff\xfe", 10, nil},
		{"中文按字截断", "一二三四五", 3, ptr("一二三")},
		{"ASCII 截断", "abcdef", 3, ptr("abc")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanText(tc.in, tc.max)
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("nil 不一致: got %v want %v", got, tc.want)
			}
			if got != nil && tc.want != nil && *got != *tc.want {
				t.Fatalf("got %q want %q", *got, *tc.want)
			}
		})
	}
}

func TestTruncateBytes(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name string
		in   string
		n    int
		want *string
	}{
		{"空串", "", 8, nil},
		{"未超长", "abc", 8, ptr("abc")},
		{"中文边界", "一二三四", 8, ptr("一二")},
		{"纯 ASCII 截断", "hello world", 5, ptr("hello")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateBytes(tc.in, tc.n)
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("nil 不一致: got %v want %v", got, tc.want)
			}
			if got != nil && tc.want != nil && *got != *tc.want {
				t.Fatalf("got %q want %q", *got, *tc.want)
			}
			if got != nil && !utf8.ValidString(*got) {
				t.Fatalf("非法 UTF-8: %q", *got)
			}
			if got != nil && len(*got) > tc.n {
				t.Fatalf("超过 %d 字节: len=%d %q", tc.n, len(*got), *got)
			}
		})
	}
}

func TestPositiveInt32(t *testing.T) {
	if positiveInt32(0) != nil {
		t.Fatal("0 应为 nil")
	}
	v := positiveInt32(42)
	if v == nil || *v != 42 {
		t.Fatalf("got %v want 42", v)
	}
	capped := positiveInt32(uint64(math.MaxInt32) + 1)
	if capped == nil || *capped != math.MaxInt32 {
		t.Fatalf("封顶: got %v", capped)
	}
}

func TestAgentInfo(t *testing.T) {
	validSHA := strings.Repeat("A", 64)
	wantLower := strings.ToLower(validSHA)
	info := agentInfo(Hello{
		BinarySHA256: validSHA,
		Host: HostInfo{
			MemoryBytes: 3 << 30,
			DiskBytes:   512 << 20, // 小于 1GiB → DiskGB nil
			CPUCores:    0,
			Hostname:    strings.Repeat("h", 300),
		},
	})
	if info.BinarySHA256 == nil || *info.BinarySHA256 != wantLower {
		t.Fatalf("SHA: got %v want %s", info.BinarySHA256, wantLower)
	}
	if info.MemoryMB == nil || *info.MemoryMB != 3072 {
		t.Fatalf("MemoryMB: got %v", info.MemoryMB)
	}
	if info.DiskGB != nil {
		t.Fatalf("DiskGB 应为 nil: %v", info.DiskGB)
	}
	if info.CPUCores != nil {
		t.Fatal("CPUCores 0 应为 nil")
	}
	if info.Hostname == nil || len(*info.Hostname) != 255 {
		t.Fatalf("Hostname 截断: len=%d", len(ptrStr(info.Hostname)))
	}
	bad := agentInfo(Hello{BinarySHA256: "not-hex"})
	if bad.BinarySHA256 != nil {
		t.Fatal("非法 hex 应为 nil")
	}
	short := agentInfo(Hello{BinarySHA256: "abc"})
	if short.BinarySHA256 != nil {
		t.Fatal("长度不对应为 nil")
	}
}

func ptrStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestRuntimeRows(t *testing.T) {
	id1 := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	id2 := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	reasonID := uuid.MustParse("00000000-0000-4000-8000-000000000099")

	rows := runtimeRows([]NodeRuntime{
		{NodeID: id1, Status: ""},
		{NodeID: id1, Status: RuntimeDegraded, Reason: "port_busy", ReasonNodeID: &reasonID},
		{NodeID: id2, Status: RuntimeRunning, Reason: "ignored", ReasonNodeID: &reasonID},
		{NodeID: id1, Status: RuntimeDown, Reason: "start_failed"},
	})
	if len(rows) != 2 {
		t.Fatalf("行数: got %d want 2", len(rows))
	}
	// 同一节点后一条为准
	if rows[0].NodeID != id1 || rows[0].Status != RuntimeDown {
		t.Fatalf("id1: %+v", rows[0])
	}
	if rows[0].Reason == nil || *rows[0].Reason != "start_failed" || rows[0].ReasonNodeID != nil {
		t.Fatalf("id1 应取后一条: reason=%v reasonNode=%v", rows[0].Reason, rows[0].ReasonNodeID)
	}
	if rows[1].Status != RuntimeRunning {
		t.Fatalf("id2 status: %s", rows[1].Status)
	}
	if rows[1].Reason != nil || rows[1].ReasonNodeID != nil {
		t.Fatalf("running 应无原因: reason=%v reasonNode=%v", rows[1].Reason, rows[1].ReasonNodeID)
	}
}

func TestRuntimeRowsCert(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-000000000010")
	notAfter := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	longDetail := strings.Repeat("x", 1100)
	rows := runtimeRows([]NodeRuntime{{
		NodeID: id,
		Status: RuntimeRunning,
		Cert: &NodeCert{
			Identifier:  "node.example.com",
			NotAfter:    &notAfter,
			ErrorCode:   "rate_limited",
			ErrorDetail: "ok",
		},
	}})
	if len(rows) != 1 {
		t.Fatalf("len=%d", len(rows))
	}
	if rows[0].CertIdentifier == nil || *rows[0].CertIdentifier != "node.example.com" {
		t.Fatalf("identifier: %v", rows[0].CertIdentifier)
	}
	if rows[0].CertNotAfter == nil || !rows[0].CertNotAfter.Equal(notAfter) {
		t.Fatalf("not_after: %v", rows[0].CertNotAfter)
	}
	if rows[0].CertErrorCode == nil || *rows[0].CertErrorCode != "rate_limited" {
		t.Fatalf("code: %v", rows[0].CertErrorCode)
	}
	if rows[0].CertErrorDetail == nil || *rows[0].CertErrorDetail != "ok" {
		t.Fatalf("detail: %v", rows[0].CertErrorDetail)
	}

	bad := runtimeRows([]NodeRuntime{{
		NodeID: id,
		Status: RuntimeRunning,
		Cert:   &NodeCert{ErrorCode: "Bad-Code", ErrorDetail: "d"},
	}})
	if bad[0].CertErrorCode != nil || bad[0].CertErrorDetail != nil {
		t.Fatalf("非法原因码应清空: code=%v detail=%v", bad[0].CertErrorCode, bad[0].CertErrorDetail)
	}

	trunc := runtimeRows([]NodeRuntime{{
		NodeID: id,
		Status: RuntimeRunning,
		Cert: &NodeCert{
			ErrorCode:   "failed",
			ErrorDetail: longDetail,
		},
	}})
	if trunc[0].CertErrorDetail == nil || len(*trunc[0].CertErrorDetail) > 1024 {
		t.Fatalf("detail 应截到 ≤1024 字节: len=%d", len(ptrStr(trunc[0].CertErrorDetail)))
	}
	if !utf8.ValidString(*trunc[0].CertErrorDetail) {
		t.Fatal("detail 应为合法 UTF-8")
	}

	nilCert := runtimeRows([]NodeRuntime{{NodeID: id, Status: RuntimeRunning}})
	if nilCert[0].CertIdentifier != nil || nilCert[0].CertNotAfter != nil || nilCert[0].CertNextAttempt != nil ||
		nilCert[0].CertErrorCode != nil || nilCert[0].CertErrorDetail != nil {
		t.Fatalf("Cert nil 时五列应全 nil: %+v", nilCert[0])
	}

	dropped := runtimeRows([]NodeRuntime{{
		NodeID: id,
		Status: "bogus",
		Cert:   &NodeCert{Identifier: "a.example.com"},
	}})
	if len(dropped) != 0 {
		t.Fatalf("非法运行状态应整条丢弃: %d", len(dropped))
	}
}

// 节点自报的自测结果不可信：认不出的原因码、越界的组号与耗时都要先规整，不能让整拍心跳撞上 00124 的 CHECK。
func TestRuntimeRowsRealityTarget(t *testing.T) {
	id := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	at := time.Date(2026, 11, 10, 4, 0, 0, 0, time.UTC)
	rows := runtimeRows([]NodeRuntime{{NodeID: id, Status: RuntimeRunning, RealityTarget: &NodeRealityTarget{
		CheckedAt: at, ErrorCode: "Bad Code!", TLS13: true, Group: 70000, HandshakeMS: 4_000_000_000,
	}}})
	r := rows[0]
	if r.RealityCheckedAt == nil || !r.RealityCheckedAt.Equal(at) || r.RealityErrorCode == nil || *r.RealityErrorCode != "unknown" ||
		r.RealityGroup == nil || *r.RealityGroup != 0 || r.RealityHandshakeMS == nil || *r.RealityHandshakeMS != maxRealityHandshakeMS ||
		r.RealityTLS13 == nil || !*r.RealityTLS13 || r.RealityHybridOK == nil || *r.RealityHybridOK || r.RealityH2 == nil {
		t.Fatalf("规整不对: %+v", r)
	}

	ok := runtimeRows([]NodeRuntime{{NodeID: id, Status: RuntimeRunning, RealityTarget: &NodeRealityTarget{
		CheckedAt: at, TLS13: true, HybridOK: true, Group: 4588, H2: true, HandshakeMS: 90,
	}}})[0]
	if ok.RealityErrorCode != nil || *ok.RealityGroup != 4588 || *ok.RealityHandshakeMS != 90 || !*ok.RealityHybridOK || !*ok.RealityH2 {
		t.Fatalf("成功结果不对: %+v", ok)
	}

	none := runtimeRows([]NodeRuntime{{NodeID: id, Status: RuntimeRunning}})[0]
	if none.RealityCheckedAt != nil || none.RealityErrorCode != nil || none.RealityTLS13 != nil || none.RealityHybridOK != nil ||
		none.RealityGroup != nil || none.RealityH2 != nil || none.RealityHandshakeMS != nil {
		t.Fatalf("没带时七列应全 nil: %+v", none)
	}
}

func TestCleanTextStripsControls(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name string
		in   string
		max  int
		want *string
	}{
		{"NUL", "a\x00b", 10, ptr("ab")},
		{"换行回车", "a\nb\rc", 10, ptr("abc")},
		{"TAB", "a\tb", 10, ptr("ab")},
		{"ESC", "a\x1b[31mb", 10, ptr("a[31mb")},
		{"DEL", "a\x7fb", 10, ptr("ab")},
		{"C1", "a\u0085b", 10, ptr("ab")},
		{"非法 UTF-8 夹在中间", "a\xffb", 10, ptr("ab")},
		{"只有空白与控制符", " \x00\n\x1b\t ", 10, nil},
		{"按字符截断", strings.Repeat("节", 10), 3, ptr("节节节")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanText(tc.in, tc.max)
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("nil 不一致: got %v want %v", got, tc.want)
			}
			if got == nil {
				return
			}
			if *got != *tc.want {
				t.Fatalf("got %q want %q", *got, *tc.want)
			}
			if !utf8.ValidString(*got) {
				t.Fatalf("结果不是合法 UTF-8: %q", *got)
			}
		})
	}
}

// 接入与 Hello 写的是同一组列，必须得到同样的规整结果。
func TestEnrollAndHelloNormalizeAlike(t *testing.T) {
	h := HostInfo{
		Hostname: " host\x1b-1\n", OS: "linux\x00", Arch: "amd64", CPUCores: 8,
		MemoryBytes: 16 << 30, DiskBytes: 200 << 30,
	}
	agent := "pdnd/1.2\r\n"
	e := enrollHostInfo(h, agent)
	a := agentInfo(Hello{AgentVersion: agent, Host: h})
	eqStr := func(field string, x, y *string) {
		t.Helper()
		if (x == nil) != (y == nil) || (x != nil && *x != *y) {
			t.Fatalf("%s 不一致: %v vs %v", field, x, y)
		}
	}
	eqInt := func(field string, x, y *int32) {
		t.Helper()
		if (x == nil) != (y == nil) || (x != nil && *x != *y) {
			t.Fatalf("%s 不一致: %v vs %v", field, x, y)
		}
	}
	eqStr("hostname", e.Hostname, a.Hostname)
	eqStr("os", e.OSName, a.OSName)
	eqStr("arch", e.Architecture, a.Architecture)
	eqStr("agent", e.AgentVersion, a.AgentVersion)
	eqInt("cpu", e.CPUCores, a.CPUCores)
	eqInt("mem", e.MemoryMB, a.MemoryMB)
	eqInt("disk", e.DiskGB, a.DiskGB)
	if *e.Hostname != "host-1" || *e.AgentVersion != "pdnd/1.2" {
		t.Fatalf("规整结果: %q %q", *e.Hostname, *e.AgentVersion)
	}
}

// 刚起来的节点端进程报上一次非正常退出：记一行 error，code 是原因；进程已经跑了一阵、或没有退出记录的不记。
func TestLogProcessExit(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	run := func(p *ProcessHealth) []observer.LoggedEntry {
		core, logs := observer.New(zap.InfoLevel)
		logProcessExit(plog.With(context.Background(), zap.New(core)), Hello{AgentVersion: "v2026.12.2", Process: p}, at)
		return logs.FilterMessage("节点端非正常退出").All()
	}
	fresh := &ProcessHealth{StartedUnix: at.Add(-2 * time.Minute).Unix(), UncleanExits24h: 3,
		LastExitUnix: at.Add(-3 * time.Minute).Unix(), LastExitReason: "panic", LastExitDetail: "panic: boom\x00 @ kernel.apply"}
	got := run(fresh)
	if len(got) != 1 || got[0].Level != zap.ErrorLevel {
		t.Fatalf("刚起来的进程报的退出要记一行 error：%+v", got)
	}
	if m := got[0].ContextMap(); m["code"] != "panic" || m["detail"] != "panic: boom @ kernel.apply" || m["agent_version"] != "v2026.12.2" {
		t.Fatalf("字段：%+v", m)
	}
	old := *fresh
	old.StartedUnix = at.Add(-2 * time.Hour).Unix()
	if got := run(&old); len(got) != 0 {
		t.Fatalf("跑了两小时的进程，上一次退出是旧事：%+v", got)
	}
	if got := run(&ProcessHealth{StartedUnix: at.Unix()}); len(got) != 0 || len(run(nil)) != 0 {
		t.Fatalf("没有退出记录不记：%+v", got)
	}
}
