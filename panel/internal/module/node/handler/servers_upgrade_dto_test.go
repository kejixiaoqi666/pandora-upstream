package handler

// 服务器 DTO 的升级字段（upgrade、last_upgrade）：值来自 fleet，形状由 node 的服务器响应给出。不连库。

import (
	"testing"
	"time"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/service"
)

func TestServerResponseUpgradeShape(t *testing.T) {
	now := time.Date(2026, 10, 21, 8, 0, 0, 0, time.UTC)
	can := serverFrom(service.Server{
		Upgrade: fleetsvc.ServerUpgradeOption{
			Available:     true,
			TargetVersion: "v2026.10.21",
		},
	})
	_, m := poolJSONKeys(t, can)
	if m["binary_sha256"] != nil {
		t.Fatalf("binary_sha256 应为 null，得到 %#v", m["binary_sha256"])
	}
	up, ok := m["upgrade"].(map[string]any)
	if !ok {
		t.Fatal("upgrade 应为对象")
	}
	if up["available"] != true || up["target_version"] != "v2026.10.21" || up["reason"] != nil {
		t.Fatalf("可升级 upgrade 形状不对：%#v", up)
	}
	if m["last_upgrade"] != nil {
		t.Fatalf("last_upgrade 应为 null，得到 %#v", m["last_upgrade"])
	}

	reasonCode := "confirm_timeout"
	blocked := serverFrom(service.Server{
		Upgrade: fleetsvc.ServerUpgradeOption{
			TargetVersion: "",
			Reason:        fleetsvc.UpgradeBlockManifestMissing,
		},
		LastUpgrade: &fleetsvc.ServerUpgradeJob{
			Status:        fleetsvc.UpgradeRolledBack,
			TargetVersion: "v2026.10.21",
			ReasonCode:    &reasonCode,
			UpdatedAt:     now,
		},
	})
	_, m = poolJSONKeys(t, blocked)
	up = m["upgrade"].(map[string]any)
	if up["target_version"] != nil || up["reason"] != fleetsvc.UpgradeBlockManifestMissing {
		t.Fatalf("不可升级 upgrade 形状不对：%#v", up)
	}
	last, ok := m["last_upgrade"].(map[string]any)
	if !ok {
		t.Fatal("last_upgrade 应为对象")
	}
	poolExpectKeys(t, poolSortedKeys(last), "reason_code", "status", "target_version", "updated_at")
}
