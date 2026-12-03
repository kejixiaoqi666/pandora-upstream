package vectors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 向量自身的完整性：manifest 里引用的文件都在，golden 目录里没有无人引用的文件，
// 夹具节点的协议名都在 nodeapi/protocols 的名单里（由面板的渲染测试保证，这里只查文件层面）。
func TestSubscriptionVectorsAreConsistent(t *testing.T) {
	dir := filepath.Join("subscription", "golden")
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Renders []struct {
			Name string `json:"name"`
			File string `json:"file"`
		} `json:"renders"`
		Expired []struct {
			Name string `json:"name"`
			File string `json:"file"`
		} `json:"expired"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest.json 不是合法 JSON: %v", err)
	}
	referenced := map[string]bool{"manifest.json": true}
	for _, r := range m.Renders {
		referenced[r.File] = true
	}
	for _, e := range m.Expired {
		referenced[e.File] = true
	}
	for file := range referenced {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Errorf("manifest 引用的 %s 不存在", file)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !referenced[entry.Name()] {
			t.Errorf("golden/%s 没有被 manifest 引用", entry.Name())
		}
	}
	nodes, err := os.ReadFile(filepath.Join("subscription", "nodes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Group string `json:"group"`
		Name  string `json:"name"`
		Type  string `json:"type"`
	}
	if err := json.Unmarshal(nodes, &fixtures); err != nil || len(fixtures) == 0 {
		t.Fatalf("nodes.json 不可用: %v", err)
	}
	for _, f := range fixtures {
		if f.Group == "" || f.Type == "" { // name 允许为空（空名回归夹具）
			t.Errorf("夹具缺 group 或 type: %+v", f)
		}
	}
}
