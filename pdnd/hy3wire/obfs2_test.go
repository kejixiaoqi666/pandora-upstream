package hy3wire

import (
	"bytes"
	"crypto/rand"
	"testing"
	"time"
)

func mustObfs2(t testing.TB, password string) *Obfs2 {
	t.Helper()
	o, err := NewObfs2(password)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func sealOne(o *Obfs2, payload []byte, pad int, now time.Time) []byte {
	var nonce [Obfs2NonceSize]byte
	_, _ = rand.Read(nonce[:])
	out := make([]byte, len(payload)+Obfs2Overhead+pad)
	n := o.Seal(out, nonce[:], payload, pad, now)
	return out[:n]
}

func TestObfs2RoundTrip(t *testing.T) {
	o := mustObfs2(t, "correct horse")
	now := time.Unix(1_800_000_000, 0)
	for _, size := range []int{0, 1, 40, 1199, 1200, 1350} {
		for _, pad := range []int{0, 1, 255} {
			payload := bytes.Repeat([]byte{0xC3}, size)
			wire := sealOne(o, payload, pad, now)
			if len(wire) != size+Obfs2Overhead+pad {
				t.Fatalf("size %d pad %d: wire %d", size, pad, len(wire))
			}
			n, ts, _, ok := o.Open(wire)
			if !ok || n != size || ts != uint32(now.Unix()) || !bytes.Equal(wire[:n], payload) {
				t.Fatalf("size %d pad %d: ok=%v n=%d ts=%d", size, pad, ok, n, ts)
			}
		}
	}
}

func TestObfs2RejectsTamperWrongKeyAndGarbage(t *testing.T) {
	o := mustObfs2(t, "k1")
	wire := sealOne(o, []byte("hello quic"), 3, time.Now())
	for i := range wire {
		bad := append([]byte(nil), wire...)
		bad[i] ^= 0x01
		if _, _, _, ok := o.Open(bad); ok {
			t.Fatalf("flipped byte %d accepted", i)
		}
	}
	if _, _, _, ok := mustObfs2(t, "k2").Open(append([]byte(nil), wire...)); ok {
		t.Fatal("wrong key accepted")
	}
	// 随机探测包：任何长度都不能被当成合法包。
	for _, size := range []int{0, 10, Obfs2Overhead - 1, Obfs2Overhead, 1250} {
		junk := make([]byte, size)
		_, _ = rand.Read(junk)
		if _, _, _, ok := o.Open(junk); ok {
			t.Fatalf("random %d bytes accepted", size)
		}
	}
	if _, err := NewObfs2(""); err == nil {
		t.Fatal("empty password accepted")
	}
}

// 补长字段不可信：解密后 padLen 大于实际内容时必须拒绝，而不是切片越界。
func TestObfs2RejectsOversizedPadLen(t *testing.T) {
	o := mustObfs2(t, "k")
	var nonce [Obfs2NonceSize]byte
	plain := []byte{0, 0, 0, 0, 0xFF, 0xFF, 'x'}
	wire := append(nonce[:], o.aead.Seal(nil, nonce[:], plain, nil)...)
	if _, _, _, ok := o.Open(wire); ok {
		t.Fatal("padLen beyond plaintext accepted")
	}
}

func TestPadFor(t *testing.T) {
	if PadFor(1200, 200) != 0 || PadFor(1500, 9) != 0 {
		t.Fatal("large packets must not be padded")
	}
	if PadFor(40, 100) != 100 || PadFor(1190, 255) != 10 {
		t.Fatal("pad must stay under the threshold")
	}
}

func TestReplayGuard(t *testing.T) {
	g := NewReplayGuard(time.Minute)
	now := time.Unix(1_800_000_000, 0)
	var a, b [Obfs2NonceSize]byte
	a[0], b[0] = 1, 2
	ts := uint32(now.Unix())
	if !g.Accept(a, ts, now) || g.Accept(a, ts, now.Add(time.Second)) {
		t.Fatal("first accept / replay reject")
	}
	if g.Accept(b, ts-61, now) || g.Accept(b, ts+61, now) {
		t.Fatal("timestamp outside window accepted")
	}
	// 客户端时钟快 W：ts = now+W 在当时合格，之后直到 ts+W 都还在时间窗里，nonce 必须一直记着。
	var c [Obfs2NonceSize]byte
	c[0] = 3
	ahead := uint32(now.Add(time.Minute).Unix())
	if !g.Accept(c, ahead, now) {
		t.Fatal("skewed but valid packet rejected")
	}
	for step := time.Duration(0); step <= 2*time.Minute; step += 10 * time.Second {
		if g.Accept(c, ahead, now.Add(step)) {
			t.Fatalf("replay accepted %v later", step)
		}
	}
}

func TestIsLongHeader(t *testing.T) {
	if !IsLongHeader([]byte{0xC0}) || IsLongHeader([]byte{0x40}) || IsLongHeader(nil) {
		t.Fatal("long header bit")
	}
}

func BenchmarkObfs2Seal1200(b *testing.B) {
	o := mustObfs2(b, "bench")
	payload := make([]byte, 1200)
	out := make([]byte, 1200+Obfs2Overhead)
	var nonce [Obfs2NonceSize]byte
	now := time.Now()
	b.SetBytes(1200)
	b.ReportAllocs()
	for b.Loop() {
		o.Seal(out, nonce[:], payload, 0, now)
	}
}

func BenchmarkObfs2Open1200(b *testing.B) {
	o := mustObfs2(b, "bench")
	wire := sealOne(o, make([]byte, 1200), 0, time.Now())
	buf := make([]byte, len(wire))
	b.SetBytes(1200)
	b.ReportAllocs()
	for b.Loop() {
		copy(buf, wire)
		if _, _, _, ok := o.Open(buf); !ok {
			b.Fatal("open")
		}
	}
}
