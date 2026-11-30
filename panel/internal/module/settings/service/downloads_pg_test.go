package service

import (
	"encoding/json"
	"testing"
)

// 真库往返：库里存的是 JSON 数组，校验失败不留半份，用户端读取与后台读取各取各的口径。
func TestDownloadsPGRoundTrip(t *testing.T) {
	svc, r, ctx, al := newPG(t)

	d, err := svc.Downloads(ctx)
	if err != nil || d.Apps == nil || len(d.Apps) != 0 {
		t.Fatalf("default: %+v %v", d, err)
	}

	in := []DownloadApp{
		{Platform: "ios", Name: "Shadowrocket", URL: "https://apps.example.test/id1"},
		{Platform: "windows", Name: "Clash Verge", URL: "https://example.test/dl/cv.exe"},
	}
	if err := svc.SetDownloads(ctx, in); err != nil {
		t.Fatalf("set: %v", err)
	}
	vals, err := r.Values(ctx, []string{keyDownloadsApps})
	if err != nil {
		t.Fatal(err)
	}
	var stored []DownloadApp
	if err := json.Unmarshal(vals[keyDownloadsApps], &stored); err != nil || len(stored) != 2 || stored[1] != in[1] {
		t.Fatalf("stored row %s: %+v %v", vals[keyDownloadsApps], stored, err)
	}
	got, err := svc.PublicDownloads(ctx)
	if err != nil || len(got.Apps) != 2 || got.Apps[0] != in[0] {
		t.Fatalf("public: %+v %v", got, err)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditDownloadsChange {
		t.Fatalf("audit %+v", al.entries)
	}

	// 校验失败不改库里已有的值、不写审计
	bad := []DownloadApp{in[0], {Platform: "mac", Name: "X", URL: "http://example.test/x"}}
	if err := svc.SetDownloads(ctx, bad); err == nil {
		t.Fatal("http url should be rejected")
	}
	after, err := svc.Downloads(ctx)
	if err != nil || len(after.Apps) != 2 {
		t.Fatalf("value changed after a rejected write: %+v %v", after, err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("rejected write audited: %d", len(al.entries))
	}

	// 清空后用户端列表为空数组
	if err := svc.SetDownloads(ctx, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	empty, err := svc.PublicDownloads(ctx)
	if err != nil || empty.Apps == nil || len(empty.Apps) != 0 {
		t.Fatalf("cleared public: %+v %v", empty, err)
	}
}
