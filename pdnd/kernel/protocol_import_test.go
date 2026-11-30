package kernel

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/aegispanel/nodeagent/clientinput"
)

// importedSettings 把出站 settings 按订阅里的节点写法（Mihomo / sing-box + pandora 扩展）编码，
// 再经 clientinput 导入还原，供集成测试走「订阅导入 → 协议出站 → NativeCore」整条路径；format 为空原样返回。
func importedSettings(t *testing.T, typ string, settings map[string]any, format string) map[string]any {
	t.Helper()
	if format == "" {
		return settings
	}
	nameKey := "name"
	if format == "sing-box" {
		nameKey = "tag"
	}
	wire, err := json.Marshal(map[string]any{nameKey: "public-import-fixture", "type": typ, "pandora": map[string]any{"version": 1, "settings": settings}})
	if err != nil {
		t.Fatal(err)
	}
	imported, err := clientinput.Decode(format, bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	if imported.Type != typ {
		t.Fatal("导入改变了协议类型")
	}
	decoder := json.NewDecoder(bytes.NewReader(imported.Settings))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}
