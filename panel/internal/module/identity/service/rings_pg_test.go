package service

import (
	"context"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/google/uuid"
)

// 设备上报：同一（设备, IP）计次不新增，换 IP 新增一行；IP 只存哈希与密文；保留期按 last_at 清。
func TestPGReportDevice(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "dev"), "Passw0rdLong1").ID
	uctx := reqmeta.With(asUser(ctx, u), reqmeta.Meta{IP: "198.51.100.81", UserAgent: "ua"})
	in := DeviceReport{Platform: "Win32", Screen: "1920x1080@1.5", Cores: 8, Timezone: "Asia/Shanghai"}

	// 开关关着（新装缺省，00209）：合规的照样回成功但不落库，不合规的照样 422——回应与开关无关
	if err := e.svc.ReportDevice(uctx, in); err != nil {
		t.Fatalf("开关关着应回成功: %v", err)
	}
	if err := e.svc.ReportDevice(uctx, DeviceReport{Screen: "big"}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("开关关着也该校验: %v", err)
	}
	var off int
	if err := e.row(ctx, `SELECT count(*) FROM user_device_probes WHERE user_id = ?`, u).Scan(&off); err != nil || off != 0 {
		t.Fatalf("开关关着落库了 %d 行 err=%v", off, err)
	}
	setDeviceProbe(t, e, ctx, true)
	for i := 0; i < 2; i++ {
		if err := e.svc.ReportDevice(uctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.ReportDevice(reqmeta.With(asUser(ctx, u), reqmeta.Meta{IP: "198.51.100.82"}), in); err != nil {
		t.Fatal(err)
	}
	var rows, hits int
	if err := e.row(ctx, `SELECT count(*), coalesce(max(hits), 0) FROM user_device_probes WHERE user_id = ?`, u).Scan(&rows, &hits); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || hits != 2 {
		t.Fatalf("rows=%d maxhits=%d", rows, hits)
	}
	var device string
	if err := e.row(ctx, `SELECT device FROM user_device_probes WHERE user_id = ? LIMIT 1`, u).Scan(&device); err != nil || device != "Win32|1920x1080@1.5|8|Asia/Shanghai" {
		t.Fatalf("device=%q err=%v", device, err)
	}

	if err := e.svc.ReportDevice(uctx, DeviceReport{Screen: "big"}); codeOf(err) != errs.ValidationFailed || fieldsOf(err)["screen"] == "" {
		t.Fatalf("screen: %v", err)
	}
	if err := e.svc.ReportDevice(uctx, DeviceReport{}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("empty: %v", err)
	}
	if err := e.svc.ReportDevice(ctx, in); err == nil {
		t.Fatal("没登录也记了")
	}

	n, err := e.svc.PurgeDeviceProbes(ctx, time.Now().Add(time.Hour), 100)
	if err != nil || n < 2 {
		t.Fatalf("purge n=%d err=%v", n, err)
	}
}

// 团伙：A、B 同注册 IP，B、C 同设备同 IP，A、B、C 一伙；D 与 C 同设备但不同 IP，不连。
func TestPGRings(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := asAdmin(ctx, uuid.New())
	mk := func(tag string) uuid.UUID { return e.mkUser(t, ctx, uniqEmail(t, tag), "Passw0rdLong1").ID }
	a, b, c, d := mk("ring-a"), mk("ring-b"), mk("ring-c"), mk("ring-d")
	setDeviceProbe(t, e, ctx, true)
	writeEvent(t, e, ctx, a, "198.51.100.91", "user.registered")
	writeEvent(t, e, ctx, b, "198.51.100.91", "user.registered")
	in := DeviceReport{Platform: "iPhone", Screen: "390x844@3", Cores: 6, Timezone: "Asia/Shanghai"}
	for _, x := range []struct {
		id uuid.UUID
		ip string
	}{{b, "198.51.100.92"}, {c, "198.51.100.92"}, {d, "198.51.100.93"}} {
		if err := e.svc.ReportDevice(reqmeta.With(asUser(ctx, x.id), reqmeta.Meta{IP: x.ip}), in); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := e.svc.Rings(actx)
	if err != nil {
		t.Fatal(err)
	}
	var ring *Ring
	for i := range rep.Items {
		for _, m := range rep.Items[i].Members {
			if m.UserID == a {
				ring = &rep.Items[i]
			}
		}
	}
	if ring == nil || ring.Size != 3 {
		t.Fatalf("没连成三人一伙: %+v", rep.Items)
	}
	ids := map[uuid.UUID]bool{}
	for _, m := range ring.Members {
		ids[m.UserID] = true
		if m.Email == "" {
			t.Fatalf("成员没补邮箱 %+v", m)
		}
	}
	if !ids[b] || !ids[c] || ids[d] {
		t.Fatalf("成员 %+v", ring.Members)
	}
	kinds := map[string]string{}
	for _, l := range ring.Links {
		kinds[l.Kind] = l.IP
	}
	if kinds[RingLinkSignupIP] != "198.51.100.91" || kinds[RingLinkDeviceIP] != "198.51.100.92" {
		t.Fatalf("连线 %+v", ring.Links)
	}
	if _, err := e.svc.Rings(ctx); err == nil {
		t.Fatal("没登录也能看")
	}
}

// setDeviceProbe 切设备特征上报开关（以一个管理员身份，写审计），并让本进程的开关快照立即失效。
func setDeviceProbe(t *testing.T, e *env, ctx context.Context, on bool) {
	t.Helper()
	if err := e.settings.SetSwitch(asAdmin(ctx, uuid.New()), settingssvc.SwitchSecurityDeviceProbe, on, "测试"); err != nil {
		t.Fatal(err)
	}
	e.settings.InvalidateSwitches()
}
