package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMarkFromDigestShapeAndStability(t *testing.T) {
	sum := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	m := MarkFromDigest(sum)
	if !markRe.MatchString(m) || len(m) != len(WatermarkPrefix)+16 {
		t.Fatalf("标记形状不对：%q", m)
	}
	if MarkFromDigest(sum) != m || MarkFromDigest([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 11}) == m {
		t.Fatal("同一摘要应得到同一标记，不同摘要应不同")
	}
	if MarkFromDigest([]byte{1, 2}) != "" {
		t.Fatal("摘要太短应返回空")
	}
}

func TestWatermarkClashKeepsFirstLineAndIsExtractable(t *testing.T) {
	mark := MarkFromDigest(make([]byte, 16))
	body := []byte("mixed-port: 7890\nproxies:\n  - name: a\n")
	out := Watermark(body, FormatClash, mark)
	if !strings.HasPrefix(string(out), "mixed-port: 7890\n# "+mark+"\n") {
		t.Fatalf("注释应在第一行之后：%q", out)
	}
	if got := ExtractMarks(string(out)); len(got) != 1 || got[0] != mark {
		t.Fatalf("提取不对：%v", got)
	}
}

func TestWatermarkSurgeManagedHeaderStaysFirst(t *testing.T) {
	mark := MarkFromDigest(make([]byte, 16))
	out := string(Watermark([]byte("#!MANAGED-CONFIG https://example.test/x interval=43200\n[General]\n"), FormatSurge, mark))
	if !strings.HasPrefix(out, "#!MANAGED-CONFIG ") {
		t.Fatalf("托管头必须仍在第一行：%q", out)
	}
}

func TestWatermarkSingboxStaysValidJSON(t *testing.T) {
	mark := MarkFromDigest(make([]byte, 16))
	for name, in := range map[string]string{
		"紧凑":  `{"log":{},"outbounds":[{"type":"direct","tag":"d"}]}`,
		"缩进":  "{\n  \"outbounds\": [\n    {\"type\": \"direct\", \"tag\": \"d\"}\n  ]\n}",
		"空数组": `{"outbounds":[]}`,
	} {
		out := Watermark([]byte(in), FormatSingbox, mark)
		var doc struct {
			Outbounds []struct{ Tag string } `json:"outbounds"`
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("%s：写完不是合法 JSON：%v\n%s", name, err, out)
		}
		found := false
		for _, o := range doc.Outbounds {
			if o.Tag == mark {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s：outbounds 里没有标记：%s", name, out)
		}
	}
}

func TestWatermarkSkipsUnsupportedFormatsAndBadMarks(t *testing.T) {
	body := []byte("trojan://x@example.test:443#n\n")
	if got := Watermark(body, FormatURI, MarkFromDigest(make([]byte, 16))); string(got) != string(body) {
		t.Fatal("URI 列表不该被改")
	}
	if got := Watermark([]byte("a: 1\n"), FormatClash, "not-a-mark"); string(got) != "a: 1\n" {
		t.Fatal("非法标记不该写入")
	}
	if got := Watermark([]byte(`{"x":1}`), FormatSingbox, MarkFromDigest(make([]byte, 16))); string(got) != `{"x":1}` {
		t.Fatal("没有 outbounds 时不该改")
	}
}
