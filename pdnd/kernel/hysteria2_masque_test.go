package kernel

import (
	"testing"

	hy2 "github.com/aegispanel/nodeagent/internal/nativewire/hysteria2"
)

func TestHysteria2MASQUEMode(t *testing.T) {
	salamander := map[string]any{"type": "salamander", "password": "x"}
	for _, tc := range []struct {
		raw     map[string]any
		want    hy2.MASQUEMode
		wantErr bool
	}{
		{map[string]any{}, hy2.MASQUEOff, false},
		{map[string]any{"hy3_mode": "turbo"}, hy2.MASQUEOff, false},
		{map[string]any{"hy3_mode": " MASQUE "}, hy2.MASQUEOnly, false},
		{map[string]any{"hy3_mode": "auto"}, hy2.MASQUEAuto, false},
		{map[string]any{"hy3_mode": "fast"}, 0, true},
		// 标准 MASQUE 客户端不会混淆：配了 obfs 的入站开 masque 谁也连不上。
		{map[string]any{"hy3_mode": "masque", "obfs": salamander}, 0, true},
		{map[string]any{"hy3_mode": "auto", "obfs": salamander}, 0, true},
		{map[string]any{"hy3_mode": "turbo", "obfs": salamander}, hy2.MASQUEOff, false},
	} {
		got, err := hysteria2MASQUEMode(tc.raw)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Fatalf("%v：得到 %v err=%v，想要 %v wantErr=%v", tc.raw, got, err, tc.want, tc.wantErr)
		}
	}
}
