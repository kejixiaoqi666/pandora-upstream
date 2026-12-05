package webapp

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// TestHomePreview 给前端 vite 开发服务（panel/frontend/dev/home-preview.ts）出首页片段：
// 读 PANDORA_HOME_PREVIEW_IN 的 Home JSON（夹具 panel/frontend/dev/home-preview.json），
// 照入口页的路径清洗、渲染（sanitizeHome → renderHome），写到 PANDORA_HOME_PREVIEW_OUT。
// 两个变量都没设时跳过，CI 与平常的 go test 不跑它；夹具是虚构数据。
func TestHomePreview(t *testing.T) {
	in, out := os.Getenv("PANDORA_HOME_PREVIEW_IN"), os.Getenv("PANDORA_HOME_PREVIEW_OUT")
	if in == "" || out == "" {
		t.Skip("只给 vite 的首页预览用：设 PANDORA_HOME_PREVIEW_IN 与 PANDORA_HOME_PREVIEW_OUT")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var h Home
	if err := dec.Decode(&h); err != nil {
		t.Fatalf("%s 不是 Home 的 JSON（键名照 home.go 的字段名，Signup 0 关 / 1 开放 / 2 邀请码）: %v", in, err)
	}
	home := sanitizeHome(h)
	if home.SiteName == "" {
		t.Fatalf("%s 的 SiteName 清洗后为空：入口页不会出片段", in)
	}
	frag := renderHome(home)
	if frag == "" {
		t.Fatal("renderHome 出了空串（模板执行失败）")
	}
	if err := os.WriteFile(out, []byte(frag), 0o644); err != nil {
		t.Fatal(err)
	}
}
