package imagesafe

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// FuzzProcess 对图片安全解码与重编码管线做模糊测试，防止解码炸弹、越界切片或超大输出。
func FuzzProcess(f *testing.F) {
	var jb, pb bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	_ = jpeg.Encode(&jb, img, nil)
	_ = png.Encode(&pb, img)

	f.Add(jb.Bytes())
	f.Add(pb.Bytes())
	f.Add([]byte("RIFF\x00\x00\x00\x00WEBP"))
	f.Add([]byte("\xFF\xD8\xFF\xE1\x00\x16Exif\x00\x00II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00"))
	f.Add([]byte("<svg onload=alert(1)>"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > MaxInputBytes+128 {
			return
		}
		res, err := Process(raw)
		if err != nil {
			return
		}
		if res.Mime != MimeJPEG && res.Mime != MimePNG {
			t.Fatalf("意外 MIME: %q", res.Mime)
		}
		if len(res.Data) == 0 || len(res.Data) > MaxOutputBytes {
			t.Fatalf("输出大小越界: %d", len(res.Data))
		}
		if len(res.Thumb) == 0 || len(res.Thumb) > MaxThumbBytes {
			t.Fatalf("缩略图大小越界: %d", len(res.Thumb))
		}
	})
}
