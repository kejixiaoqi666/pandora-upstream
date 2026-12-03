package service

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

type wmSwitch struct{ on bool }

func (w *wmSwitch) WatermarkOn() bool { return w.on }

func TestPullWatermarkAndTraceBack(t *testing.T) {
	de, ctx, user, _, token := setupPull(t)
	sw := &wmSwitch{}
	de.svc.UseWatermark(sw)

	// 开关关着：正文里没有标记
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	if got := render.ExtractMarks(string(res.Body)); len(got) != 0 {
		t.Fatalf("开关关着不该有标记：%v", got)
	}

	// 开着：正文带且只带一个标记，重复拉取标记不变，能查回账号
	sw.on = true
	first, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("拉取: %v", err)
	}
	marks := render.ExtractMarks(string(first.Body))
	if len(marks) != 1 {
		t.Fatalf("应有一个标记：%v\n%s", marks, first.Body)
	}
	again, _ := pull(de, ctx, token, testPrefix)
	if m2 := render.ExtractMarks(string(again.Body)); len(m2) != 1 || m2[0] != marks[0] {
		t.Fatalf("同一份凭据标记应固定：%v vs %v", m2, marks)
	}
	owners, err := de.svc.MarkOwners(ctx, "转贴的内容\n"+string(first.Body)+"\n尾")
	if err != nil || len(owners) != 1 || owners[0].UserID != user || owners[0].Revoked || owners[0].Mark != marks[0] {
		t.Fatalf("查回：%+v %v", owners, err)
	}
	// 没标记、或标记不属于任何凭据：空
	if o, err := de.svc.MarkOwners(ctx, "没有标记"); err != nil || len(o) != 0 {
		t.Fatalf("无标记：%+v %v", o, err)
	}
	if o, err := de.svc.MarkOwners(ctx, "# "+render.MarkFromDigest(make([]byte, 16))); err != nil || len(o) != 0 {
		t.Fatalf("陌生标记：%+v %v", o, err)
	}
	if !strings.Contains(string(first.Body), "proxies") {
		t.Fatalf("加水印不能破坏正文：\n%s", first.Body)
	}
}

// 专属 SNI：开关开着时不校验证书的 hy2 线路 SNI 带短码，共享线路不被改，节点日志里的短码能查回账号。
func TestPullSNIMarkAndTraceBack(t *testing.T) {
	de, ctx, user, _, token := setupPull(t)
	sw := &wmSwitch{}
	de.svc.UseWatermark(sw)
	de.nodes.nodes = []render.Node{
		{Name: "东京 02", Type: "hysteria2", Host: "jp.example.test", Port: 8443, TrafficRate: 1,
			Config: map[string]any{"server_name": "edge.example.test", "allow_insecure": true}},
	}
	uri := pullCtx(ctx, "198.51.100.7", "v2rayN/6.0")
	body := func() string {
		res, err := de.svc.Pull(uri, PullRequest{Prefix: testPrefix, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return wiringURIBody(t, res.Body)
	}

	if b := body(); !strings.Contains(b, "sni=edge.example.test") {
		t.Fatalf("开关关着 SNI 应原样：%s", b)
	}
	sw.on = true
	b := body()
	marks := render.ExtractSNIMarks(b)
	if len(marks) != 1 || !strings.Contains(b, "sni=edge-"+marks[0]+".example.test") {
		t.Fatalf("开关开着 SNI 应带一个短码：%v\n%s", marks, b)
	}
	if got := de.nodes.nodes[0].Config["server_name"]; got != "edge.example.test" {
		t.Fatalf("共享线路被改了：%v", got)
	}
	owners, err := de.svc.MarkOwners(ctx, "udp 203.0.113.9 sni=edge-"+marks[0]+".example.test auth=fail")
	if err != nil || len(owners) != 1 || owners[0].UserID != user || owners[0].Mark != marks[0] {
		t.Fatalf("短码查回：%+v %v", owners, err)
	}
	if o, err := de.svc.MarkOwners(ctx, "sni=edge-aaaaaaaa.example.test"); err != nil || len(o) != 0 {
		t.Fatalf("陌生短码：%+v %v", o, err)
	}
}

// Reality 专属 short_id：开关开着、节点端声明了能力时 sid 改成「原值 + 凭据码」；没声明能力的不改；
// 节点日志里的 short_id 能查回本人。
func TestPullRealitySIDMarkAndTraceBack(t *testing.T) {
	de, ctx, user, _, token := setupPull(t)
	sw := &wmSwitch{}
	de.svc.UseWatermark(sw)
	reality := func(name string, markable bool) render.Node {
		return render.Node{Name: name, Type: "vless", Host: "jp.example.test", Port: 443, TrafficRate: 1, RealitySIDMark: markable,
			Config: map[string]any{"security": "reality", "server_names": []any{"www.example.test"},
				"public_key": "dGVzdC1wdWJsaWMta2V5LWZvci1yZWFsaXR5LXRlc3Q", "short_ids": []any{"ab12cd34"}}}
	}
	de.nodes.nodes = []render.Node{reality("东京 R1", true), reality("东京 R2", false)}
	uri := pullCtx(ctx, "198.51.100.7", "v2rayN/6.0")
	body := func() string {
		res, err := de.svc.Pull(uri, PullRequest{Prefix: testPrefix, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return wiringURIBody(t, res.Body)
	}

	if b := body(); strings.Count(b, "sid=ab12cd34&")+strings.Count(b, "sid=ab12cd34#") != 2 {
		t.Fatalf("开关关着 sid 应原样：%s", b)
	}
	sw.on = true
	b := body()
	marks := render.ExtractSIDMarks(b)
	if len(marks) != 1 || !strings.Contains(b, "sid=ab12cd34"+marks[0]) {
		t.Fatalf("开关开着、节点端支持时 sid 应带一个凭据码：%v\n%s", marks, b)
	}
	if strings.Count(b, "sid=ab12cd34"+marks[0]) != 1 {
		t.Fatalf("节点端不支持的线路不该改：%s", b)
	}
	if got := de.nodes.nodes[0].Config["short_ids"].([]any)[0]; got != "ab12cd34" {
		t.Fatalf("共享线路被改了：%v", got)
	}
	logLine := `time=2026-12-03T10:00:00Z level=INFO msg="Reality 专属 short_id" local=0.0.0.0:443 remote=203.0.113.0/24 sni=www.example.test short_id=ab12cd34` + marks[0]
	owners, err := de.svc.MarkOwners(ctx, logLine)
	if err != nil || len(owners) != 1 || owners[0].UserID != user || owners[0].Mark != marks[0] {
		t.Fatalf("short_id 查回：%+v %v", owners, err)
	}
	if o, err := de.svc.MarkOwners(ctx, "short_id=ab12cd3400000001"); err != nil || len(o) != 0 {
		t.Fatalf("陌生凭据码：%+v %v", o, err)
	}
}
