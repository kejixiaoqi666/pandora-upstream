//go:build linux

package hysteria2

import (
	"testing"
)

// 同一份 packetObfs 接口下比较 Salamander 与 obfs2 的每包开销（批量混淆层就是这样调的）。
func benchObfs(b *testing.B, obfs packetObfs, size int) {
	src := make([]byte, size)
	src[0] = 0x40 // 短包头：obfs2 不走防重放
	dst := make([]byte, size+obfs.maxOverhead())
	rnd := make([]byte, obfs.randSize())
	b.Run("seal", func(b *testing.B) {
		b.SetBytes(int64(size))
		b.ReportAllocs()
		for b.Loop() {
			obfs.seal(dst, src, rnd, false)
		}
	})
	n := obfs.seal(dst, src, rnd, false)
	wire := append([]byte(nil), dst[:n]...)
	buf := make([]byte, len(wire))
	b.Run("open", func(b *testing.B) {
		b.SetBytes(int64(size))
		b.ReportAllocs()
		for b.Loop() {
			copy(buf, wire)
			if obfs.open(buf) != size {
				b.Fatal("open")
			}
		}
	})
}

func BenchmarkObfsSalamander1200(b *testing.B) {
	benchObfs(b, newSalamanderObfs([]byte("bench-password")), 1200)
}

func BenchmarkObfsObfs2_1200(b *testing.B) {
	obfs, err := newObfs2Obfs("bench-password")
	if err != nil {
		b.Fatal(err)
	}
	benchObfs(b, obfs, 1200)
}
