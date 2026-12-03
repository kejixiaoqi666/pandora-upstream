package service

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// 前端假后端的能力清单是 nodeCapabilities 的原样导出。改了能力表后在 panel/ 下重导：
//
//	go test ./internal/module/node/service/ -run TestMockCapabilitiesMatchGo -update
var updateMockCapabilities = flag.Bool("update", false, "重写前端假后端的 node-capabilities.ts")

var mockCapabilitiesPath = filepath.Join("..", "..", "..", "..", "frontend", "dev", "mock", "admin", "node-capabilities.ts")

func TestMockCapabilitiesMatchGo(t *testing.T) {
	rows := make([][3]string, 0, len(nodeCapabilities))
	for _, d := range nodeCapabilities {
		rows = append(rows, [3]string{d.code, d.label, d.missing})
	}
	b, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want := "// 由 panel/internal/module/node/service/capabilities_mock_test.go 从 nodeCapabilities 导出，不要手改。\n" +
		"// prettier-ignore\nexport const NODE_CAPABILITIES = " + string(b) + " as const\n"
	if *updateMockCapabilities {
		if err := os.WriteFile(mockCapabilitiesPath, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(mockCapabilitiesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s 与 Go 的 nodeCapabilities 不一致；在 panel/ 下跑 go test ./internal/module/node/service/ -run TestMockCapabilitiesMatchGo -update 重导", mockCapabilitiesPath)
	}
}
