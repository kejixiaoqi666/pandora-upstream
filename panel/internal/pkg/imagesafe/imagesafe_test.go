package imagesafe

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// 测试图都是在这里现画的虚构图。

func solid(w, h int, c color.Color) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	return img
}

func encJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func encPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pngChunk 拼一个 PNG 块（长度、类型、数据、CRC）。
func pngChunk(typ string, data []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
	b.WriteString(typ)
	b.Write(data)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(typ), data...)))
	return b.Bytes()
}

// withAPP1 在 JPEG 的 SOI 后插一个 EXIF APP1 段：方向 o，外加一段假 GPS 文本（看它会不会留到输出里）。
func withAPP1(jpg []byte, o uint16, marker string) []byte {
	var t bytes.Buffer
	t.WriteString("MM\x00\x2a")
	_ = binary.Write(&t, binary.BigEndian, uint32(8))
	_ = binary.Write(&t, binary.BigEndian, uint16(1))
	_ = binary.Write(&t, binary.BigEndian, []uint16{0x0112, 3})
	_ = binary.Write(&t, binary.BigEndian, uint32(1))
	_ = binary.Write(&t, binary.BigEndian, []uint16{o, 0})
	_ = binary.Write(&t, binary.BigEndian, uint32(0))
	t.WriteString(marker)
	seg := append([]byte("Exif\x00\x00"), t.Bytes()...)
	var b bytes.Buffer
	b.Write(jpg[:2])
	b.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&b, binary.BigEndian, uint16(len(seg)+2))
	b.Write(seg)
	b.Write(jpg[2:])
	return b.Bytes()
}

func TestRejectsNonImages(t *testing.T) {
	cases := map[string][]byte{
		"svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`),
		"html":  []byte("<!doctype html><script>alert(1)</script>"),
		"pdf":   []byte("%PDF-1.7\n1 0 obj\n"),
		"gif":   []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"empty": {},
		// 文件头像 PNG 但不是 PNG（只认魔数后还要真的解得开）
		"fake-png": []byte("\x89PNG\r\n\x1a\n<script>alert(1)</script>"),
	}
	for name, b := range cases {
		if _, err := Process(b); !errors.Is(err, ErrFormat) && !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s：应拒收，得 %v", name, err)
		}
	}
}

func TestOversizeInput(t *testing.T) {
	if _, err := Process(make([]byte, MaxInputBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超过 %d 字节应拒，得 %v", MaxInputBytes, err)
	}
}

// 解压炸弹：只有一个 IHDR 声称 30000×30000（或 7000×7000 = 4900 万像素）的 PNG，没有像素数据。
// 应在读尺寸这一步就拒，不分配像素缓冲（真去解码会报 ErrCorrupt，而不是 ErrTooBig）。
func TestDecompressionBombRejectedBeforeDecode(t *testing.T) {
	for _, d := range [][2]uint32{{30000, 30000}, {7000, 7000}, {20001, 10}} {
		ihdr := make([]byte, 13)
		binary.BigEndian.PutUint32(ihdr, d[0])
		binary.BigEndian.PutUint32(ihdr[4:], d[1])
		ihdr[8], ihdr[9] = 8, 6 // 8 位 RGBA
		b := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", ihdr)...)
		if _, err := Process(b); !errors.Is(err, ErrTooBig) {
			t.Errorf("%v：应在解码前按尺寸拒（ErrTooBig），得 %v", d, err)
		}
	}
}

// 拼接文件：合法 JPEG 后面夹带 HTML。输出只有重新编码的像素，夹带的内容不在里面。
func TestPolyglotTrailerDropped(t *testing.T) {
	raw := append(encJPEG(t, solid(64, 64, color.NRGBA{200, 10, 10, 255})), []byte("<html><script>alert(1)</script>")...)
	res, err := Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(res.Data, []byte("<script>")) || bytes.Contains(res.Thumb, []byte("<script>")) {
		t.Fatal("夹带的 HTML 留到了输出里")
	}
	if res.Mime != MimeJPEG || sniff(res.Data) != fmtJPEG {
		t.Fatalf("输出应是 JPEG：%s", res.Mime)
	}
}

func TestExifStrippedAndOrientationApplied(t *testing.T) {
	raw := withAPP1(encJPEG(t, solid(40, 20, color.NRGBA{10, 200, 10, 255})), 6, "GPS-SECRET-31.2304N")
	if jpegOrientation(raw) != 6 {
		t.Fatalf("应读出方向 6，得 %d", jpegOrientation(raw))
	}
	res, err := Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(res.Data, []byte("GPS-SECRET")) || bytes.Contains(res.Data, []byte("Exif\x00\x00")) {
		t.Fatal("EXIF 留到了输出里")
	}
	if res.Width != 20 || res.Height != 40 {
		t.Fatalf("方向 6 应转成 20×40，得 %d×%d", res.Width, res.Height)
	}
}

func TestPNGTextChunkStrippedAndAlphaKept(t *testing.T) {
	src := encPNG(t, solid(32, 32, color.NRGBA{0, 0, 255, 128}))
	// 在 IEND 前塞一个 tEXt 块
	iend := bytes.LastIndex(src, []byte("IEND")) - 4
	raw := append(append(append([]byte{}, src[:iend]...), pngChunk("tEXt", []byte("Comment\x00SECRET-TEXT"))...), src[iend:]...)
	res, err := Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mime != MimePNG {
		t.Fatalf("带透明的应出 PNG，得 %s", res.Mime)
	}
	if bytes.Contains(res.Data, []byte("SECRET-TEXT")) {
		t.Fatal("PNG 文本块留到了输出里")
	}
}

func TestOpaquePNGBecomesJPEG(t *testing.T) {
	res, err := Process(encPNG(t, solid(50, 30, color.NRGBA{1, 2, 3, 255})))
	if err != nil {
		t.Fatal(err)
	}
	if res.Mime != MimeJPEG || res.Width != 50 || res.Height != 30 || res.ThumbW != 50 {
		t.Fatalf("不透明 PNG 应出同尺寸 JPEG：%+v", res)
	}
}

func TestFitSize(t *testing.T) {
	for _, c := range [][4]int{
		{1000, 800, 1000, 800},     // 不放大
		{4000, 3000, 2666, 2000},   // 短边封顶
		{1264, 7675, 1264, 7675},   // 手机长截图不缩
		{1200, 12000, 1000, 10000}, // 长边封顶
		{3000, 20000, 1500, 10000},
	} {
		if w, h := fitSize(c[0], c[1]); w != c[2] || h != c[3] {
			t.Errorf("fitSize(%d,%d) = %d,%d，期望 %d,%d", c[0], c[1], w, h, c[2], c[3])
		}
	}
	if w, h := thumbSize(1264, 7675); h != ThumbEdge || w != 65 {
		t.Errorf("缩略图 %d×%d", w, h)
	}
}

func TestWebPAccepted(t *testing.T) {
	// 1×1 的无损 WebP
	raw, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	res, err := Process(raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Width != 1 || res.Height != 1 {
		t.Fatalf("得 %+v", res)
	}
}

func TestOrientationParserNeverPanics(t *testing.T) {
	base := withAPP1(encJPEG(t, solid(8, 8, color.White)), 3, "")
	for i := 2; i < len(base) && i < 80; i++ {
		jpegOrientation(base[:i])
		mut := append([]byte{}, base...)
		mut[i] ^= 0xFF
		jpegOrientation(mut)
	}
}
