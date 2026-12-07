package handler

import (
	"bytes"
	"testing"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
)

// FuzzSubscribeImportAndParams 对订阅导入页判断与模板渲染做模糊测试，确保不会出现脚本注入或崩溃。
func FuzzSubscribeImportAndParams(f *testing.F) {
	f.Add("text/html", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)", "document", "navigate", "</script><script>alert(1)</script>", "__NONCE__", "__IMPORT_DATA__")
	f.Add("*/*", "clash-verge/v1.7.0", "", "", "站点 & <tag>", "nonce123", "https://example.test/sub")
	f.Add("text/html", "Mozilla/5.0 Android", "", "", "a", "b", "c")

	shell := []byte(`<!doctype html><html><head><style nonce="__NONCE__">body{}</style></head><body><script nonce="__NONCE__">window.__DATA__=__IMPORT_DATA__;</script></body></html>`)

	f.Fuzz(func(t *testing.T, accept, ua, fetchDest, fetchMode, siteName, nonce, link string) {
		_ = wantsImportPage(accept, ua, fetchDest, fetchMode)
		_ = importDevice(ua)
		_ = importPageCSP(nonce)

		out, err := renderImportPage(shell, service.ImportView{
			SiteName:    siteName,
			Label:       siteName,
			PlanName:    siteName,
			ProfileName: siteName,
			Link:        link,
			Used:        1024,
			Total:       2048,
			ExpireText:  "2026-12-31",
		}, nonce)
		if err != nil {
			t.Fatalf("renderImportPage 失败: %v", err)
		}
		// 注入的数据里即使包含 </script>，经 json.Marshal 后也不得出现未转义闭合标签（只允许模板原本的一个）。
		if bytes.Count(bytes.ToLower(out), []byte("</script>")) != 1 {
			t.Fatalf("输出出现额外的 </script> 标签")
		}
	})
}
