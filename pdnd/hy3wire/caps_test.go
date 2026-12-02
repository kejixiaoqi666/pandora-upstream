package hy3wire

import "testing"

func TestParseCaps(t *testing.T) {
	if got := ParseCaps(""); got != 0 {
		t.Fatalf("empty caps = %v, want 0", got)
	}
	got := ParseCaps(" adaptive-cc , obfs2,unknown ")
	want := CapAdaptiveCC | CapObfs2
	if got != want {
		t.Fatalf("caps = %v, want %v", got, want)
	}
	if !got.Has(CapAdaptiveCC) || got.Has(CapFEC) {
		t.Fatalf("Has 判定不对: %v", got)
	}
}

func TestParseCapsStrict(t *testing.T) {
	if _, err := ParseCapsStrict("adaptive-cc,obfs2"); err != nil {
		t.Fatalf("已知能力报错: %v", err)
	}
	if _, err := ParseCapsStrict("adaptive-cc,typo"); err == nil {
		t.Fatal("未知能力没有报错")
	}
}

func TestCapabilityString(t *testing.T) {
	// 输出顺序固定，协商结果可直接按字符串比较。
	got := (CapTCPFallback | CapAdaptiveCC | CapPortPool).String()
	want := "adaptive-cc,portpool,tcp-fallback"
	if got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	if (Capability(0)).String() != "" {
		t.Fatal("空集合应输出空串")
	}
}

func TestCapabilityIntersect(t *testing.T) {
	client := CapAdaptiveCC | CapFEC | CapMultipath
	server := CapAdaptiveCC | CapObfs2 | CapMultipath
	got := client & server
	want := CapAdaptiveCC | CapMultipath
	if got != want {
		t.Fatalf("交集 = %v, want %v", got, want)
	}
}
