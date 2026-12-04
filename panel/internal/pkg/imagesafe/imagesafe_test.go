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

	"golang.org/x/image/webp"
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
		// 文件头像 PNG / JPEG / WebP 但结构不对
		"fake-png":  []byte("\x89PNG\r\n\x1a\n<script>alert(1)</script>"),
		"fake-jpeg": []byte("\xFF\xD8\xFF<script>alert(1)</script>"),
		"fake-webp": []byte("RIFF\x10\x00\x00\x00WEBP<script>alert"),
	}
	for name, b := range cases {
		if _, err := Check(b, Image); !errors.Is(err, ErrFormat) && !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s：应拒收，得 %v", name, err)
		}
	}
}

func TestOversizeInput(t *testing.T) {
	if _, err := Check(make([]byte, MaxBytes+1), Image); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超过 %d 字节应拒，得 %v", MaxBytes, err)
	}
	if _, err := Check(make([]byte, MaxThumbBytes+1), Thumb); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("缩略图超过 %d 字节应拒，得 %v", MaxThumbBytes, err)
	}
}

// 尺寸只按文件头读：声称 30000×30000 的 PNG 没有像素数据也不会去分配缓冲，直接按尺寸拒。
func TestDimensionsCheckedFromHeader(t *testing.T) {
	bad := [][2]uint32{{30000, 30000}, {2001, 2001}, {1000, 10001}}
	for _, d := range bad {
		if _, err := Check(headerOnlyPNG(d[0], d[1]), Image); !errors.Is(err, ErrTooBig) {
			t.Errorf("%v：应按尺寸拒（ErrTooBig），得 %v", d, err)
		}
	}
	if _, err := Check(headerOnlyPNG(1170, 9000), Image); err != nil {
		t.Errorf("手机长截图尺寸应放行，得 %v", err)
	}
	if _, err := Check(headerOnlyPNG(801, 400), Thumb); !errors.Is(err, ErrTooBig) {
		t.Errorf("缩略图超过 %d 应拒，得 %v", MaxThumbEdge, err)
	}
}

func headerOnlyPNG(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr, w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8 位 RGBA
	b := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", ihdr)...)
	return append(b, pngChunk("IEND", nil)...)
}

// 拼接文件：合法 JPEG 后面夹带 HTML。EOI 之后的不留，图照样解得开。
func TestJPEGTrailerDropped(t *testing.T) {
	raw := append(encJPEG(t, solid(64, 48, color.NRGBA{200, 10, 10, 255})), []byte("<html><script>alert(1)</script>")...)
	res, err := Check(raw, Image)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(res.Data, []byte("<script>")) {
		t.Fatal("夹带的 HTML 留到了输出里")
	}
	if res.Mime != MimeJPEG || res.Width != 64 || res.Height != 48 {
		t.Fatalf("得 %s %d×%d", res.Mime, res.Width, res.Height)
	}
	mustDecode(t, res)
}

func TestJPEGExifAndCommentStripped(t *testing.T) {
	src := withAPP1(encJPEG(t, solid(40, 20, color.NRGBA{10, 200, 10, 255})), 1, "GPS-SECRET-31.2304N")
	// 再在 SOI 后插一个注释段
	com := []byte("SECRET-COMMENT")
	raw := append(append(append([]byte{}, src[:2]...), 0xFF, 0xFE, 0, byte(len(com)+2)), append(com, src[2:]...)...)
	res, err := Check(raw, Image)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"GPS-SECRET", "Exif\x00\x00", "SECRET-COMMENT"} {
		if bytes.Contains(res.Data, []byte(s)) {
			t.Fatalf("%q 留到了输出里", s)
		}
	}
	mustDecode(t, res)
}

// 带 EXIF 方向的 JPEG 拒收：剥掉 EXIF 会躺倒，浏览器端出的图不会带方向。
func TestJPEGWithOrientationRejected(t *testing.T) {
	raw := withAPP1(encJPEG(t, solid(40, 20, color.White)), 6, "")
	if _, err := Check(raw, Image); !errors.Is(err, ErrRotated) {
		t.Fatalf("应回 ErrRotated，得 %v", err)
	}
}

func TestPNGTextChunkStrippedAndAlphaKept(t *testing.T) {
	src := encPNG(t, solid(32, 32, color.NRGBA{0, 0, 255, 128}))
	// 在 IEND 前塞一个 tEXt 块，IEND 后再夹带一段
	iend := bytes.LastIndex(src, []byte("IEND")) - 4
	raw := append(append(append([]byte{}, src[:iend]...), pngChunk("tEXt", []byte("Comment\x00SECRET-TEXT"))...), src[iend:]...)
	raw = append(raw, []byte("<script>alert(1)</script>")...)
	res, err := Check(raw, Image)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mime != MimePNG || bytes.Contains(res.Data, []byte("SECRET-TEXT")) || bytes.Contains(res.Data, []byte("<script>")) {
		t.Fatalf("文本块或尾部夹带留到了输出里（%s）", res.Mime)
	}
	img := mustDecode(t, res)
	if _, _, _, a := img.At(0, 0).RGBA(); a == 0xffff {
		t.Fatal("透明丢了")
	}
}

// 1×1 的无损 WebP
const webp1x1 = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

// webpWith 把 1×1 的 VP8L 包进扩展格式：VP8X（flags）+ 图像块 + 额外的块，外加 RIFF 之外的尾巴。
func webpWith(t *testing.T, flags byte, extra ...[]byte) []byte {
	t.Helper()
	simple, _ := base64.StdEncoding.DecodeString(webp1x1)
	vp8l := simple[12:]
	vp8x := []byte("VP8X\x0a\x00\x00\x00")
	vp8x = append(vp8x, flags, 0, 0, 0, 0, 0, 0, 0, 0, 0) // 画布 1×1（存的是减一）
	body := append(append([]byte("WEBP"), vp8x...), vp8l...)
	for _, e := range extra {
		body = append(body, e...)
	}
	out := append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...)
	return append(append(out, body...), []byte("<script>alert(1)</script>")...)
}

func riffChunk(typ string, data []byte) []byte {
	c := append([]byte(typ), binary.LittleEndian.AppendUint32(nil, uint32(len(data)))...)
	c = append(c, data...)
	if len(data)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

func TestWebPAccepted(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString(webp1x1)
	res, err := Check(raw, Image)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mime != MimeWebP || res.Width != 1 || res.Height != 1 {
		t.Fatalf("得 %+v", res)
	}
	mustDecode(t, res)
}

func TestWebPMetadataStripped(t *testing.T) {
	raw := webpWith(t, vp8xEXIF|vp8xXMP|vp8xICC, riffChunk("EXIF", []byte("GPS-SECRET")), riffChunk("XMP ", []byte("XMP-SECRET")))
	res, err := Check(raw, Image)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"GPS-SECRET", "XMP-SECRET", "<script>"} {
		if bytes.Contains(res.Data, []byte(s)) {
			t.Fatalf("%q 留到了输出里", s)
		}
	}
	if res.Data[20] != 0 {
		t.Fatalf("VP8X 的 ICC/EXIF/XMP 标志应清掉，得 %#x", res.Data[20])
	}
	if got := int(binary.LittleEndian.Uint32(res.Data[4:])); got != len(res.Data)-8 {
		t.Fatalf("RIFF 长度 %d 与实际 %d 不符", got, len(res.Data)-8)
	}
	if _, err := webp.DecodeConfig(bytes.NewReader(res.Data)); err != nil {
		t.Fatal(err)
	}
}

func TestAnimatedWebPRejected(t *testing.T) {
	raw := webpWith(t, vp8xAnim, riffChunk("ANIM", make([]byte, 6)))
	if _, err := Check(raw, Image); !errors.Is(err, ErrFormat) {
		t.Fatalf("动图应拒，得 %v", err)
	}
}

// 逐字节截断、翻转：只许报错，不许崩。
func TestMalformedNeverPanics(t *testing.T) {
	webp, _ := base64.StdEncoding.DecodeString(webp1x1)
	for _, base := range [][]byte{
		encJPEG(t, solid(8, 8, color.White)),
		encPNG(t, solid(8, 8, color.NRGBA{1, 2, 3, 100})),
		webp,
		webpWith(t, vp8xEXIF, riffChunk("EXIF", []byte("x"))),
	} {
		for i := 0; i < len(base); i++ {
			_, _ = Check(base[:i], Image)
			mut := append([]byte{}, base...)
			mut[i] ^= 0xFF
			_, _ = Check(mut, Image)
		}
	}
}

func mustDecode(t *testing.T, r Result) image.Image {
	t.Helper()
	var (
		img image.Image
		err error
	)
	switch r.Mime {
	case MimeJPEG:
		img, err = jpeg.Decode(bytes.NewReader(r.Data))
	case MimePNG:
		img, err = png.Decode(bytes.NewReader(r.Data))
	default:
		img, err = webp.Decode(bytes.NewReader(r.Data))
	}
	if err != nil {
		t.Fatalf("核对后的字节解不开：%v", err)
	}
	return img
}

func TestSniff(t *testing.T) {
	for _, c := range []struct {
		in   []byte
		want string
	}{
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0}, MimeJPEG},
		{append([]byte{}, pngSig...), MimePNG},
		{[]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), MimeWebP},
		{[]byte("GIF89a"), ""},
		{nil, ""},
	} {
		if got := Sniff(c.in); got != c.want {
			t.Errorf("Sniff(% x) = %q, want %q", c.in, got, c.want)
		}
	}
}
