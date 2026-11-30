// Package imagesafe 把用户上传的图片变成可以放心保存和下发的字节：按文件头认格式（只认 JPEG、PNG、WebP），
// 先读尺寸再解码（挡解压炸弹），按 EXIF 方向摆正，缩到「短边 ≤ 2000、长边 ≤ 10000」，再重新编码——
// 不透明的出 JPEG（质量 80），带透明的出 PNG（最佳压缩），另出一张 JPEG 缩略图。
//
// 只返回重新编码的字节：EXIF（含 GPS）、ICC、PNG 文本块、文件尾夹带的任何数据都不会留下。
// 纯计算，不碰库与网络；解码要占几十到上百 MB 内存，并发由调用方控制（support 的并发闸）。
package imagesafe

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// 输出格式。
const (
	MimeJPEG = "image/jpeg"
	MimePNG  = "image/png"
)

// 上限。改了要同步迁移 00136 的 CHECK（byte_size、thumb_size、宽高）与前端的提示。
const (
	// MaxInputBytes 是上传原文的上限
	MaxInputBytes = 10 << 20
	// MaxInputEdge、MaxInputPixels 是解码前按文件头读出的尺寸上限：超了不解码（一张 40 MP 的图解码后约 160 MB）
	MaxInputEdge   = 20000
	MaxInputPixels = 40_000_000
	// MaxShortEdge、MaxLongEdge 是输出尺寸：短边不超过 2000，长边不超过 10000（手机长截图要保住宽度，不能按长边缩）
	MaxShortEdge = 2000
	MaxLongEdge  = 10000
	// MaxOutputBytes 是重新编码后单张的上限
	MaxOutputBytes = 3 << 20
	// ThumbEdge 是缩略图的长边，MaxThumbBytes 是它的上限
	ThumbEdge     = 400
	MaxThumbBytes = 512 << 10
	// JPEGQuality 是输出质量；体积还超上限时依次降到 jpegFallback 里的质量
	JPEGQuality  = 80
	thumbQuality = 75
)

var jpegFallback = []int{70, 60}

// 错误。调用方据此回 422（格式、尺寸、损坏）或 413（体积）。
var (
	ErrFormat   = errors.New("imagesafe: 只支持 JPEG、PNG、WebP")
	ErrTooLarge = errors.New("imagesafe: 图片体积超过上限")
	ErrTooBig   = errors.New("imagesafe: 图片尺寸超过上限")
	ErrCorrupt  = errors.New("imagesafe: 图片无法解码")
)

// Result 是处理后的图片。
type Result struct {
	Mime          string
	Data          []byte
	Width, Height int
	Thumb         []byte
	ThumbW        int
	ThumbH        int
}

type format int

const (
	fmtUnknown format = iota
	fmtJPEG
	fmtPNG
	fmtWebP
)

// sniff 按文件头认格式，不看扩展名与客户端给的 Content-Type。
func sniff(b []byte) format {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return fmtJPEG
	case len(b) >= 8 && bytes.Equal(b[:8], []byte("\x89PNG\r\n\x1a\n")):
		return fmtPNG
	case len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return fmtWebP
	}
	return fmtUnknown
}

func decodeConfig(f format, r io.Reader) (image.Config, error) {
	switch f {
	case fmtJPEG:
		return jpeg.DecodeConfig(r)
	case fmtPNG:
		return png.DecodeConfig(r)
	default:
		return webp.DecodeConfig(r)
	}
}

func decode(f format, r io.Reader) (image.Image, error) {
	switch f {
	case fmtJPEG:
		return jpeg.Decode(r)
	case fmtPNG:
		return png.Decode(r)
	default:
		return webp.Decode(r)
	}
}

// Process 处理一张上传的图片。raw 由调用方先按 MaxInputBytes 限读。
func Process(raw []byte) (Result, error) {
	if len(raw) > MaxInputBytes {
		return Result{}, ErrTooLarge
	}
	f := sniff(raw)
	if f == fmtUnknown {
		return Result{}, ErrFormat
	}
	cfg, err := decodeConfig(f, bytes.NewReader(raw))
	if err != nil {
		return Result{}, ErrCorrupt
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxInputEdge || cfg.Height > MaxInputEdge ||
		int64(cfg.Width)*int64(cfg.Height) > MaxInputPixels {
		return Result{}, ErrTooBig
	}
	img, err := decode(f, bytes.NewReader(raw))
	if err != nil {
		return Result{}, ErrCorrupt
	}
	if f == fmtJPEG {
		img = orient(img, jpegOrientation(raw))
	}
	opaque := isOpaque(img)

	w, h := fitSize(img.Bounds().Dx(), img.Bounds().Dy())
	out := scale(img, w, h, opaque)

	res := Result{Width: w, Height: h}
	if opaque {
		res.Mime = MimeJPEG
		res.Data, err = encodeJPEG(out)
	} else {
		res.Mime = MimePNG
		res.Data, err = encodePNG(out)
		if err == nil && len(res.Data) > MaxOutputBytes {
			// 透明的大图压不下来时铺白底出 JPEG，宁可丢透明也不拒收
			res.Mime = MimeJPEG
			res.Data, err = encodeJPEG(onWhite(out))
		}
	}
	if err != nil {
		return Result{}, err
	}

	tw, th := thumbSize(w, h)
	thumb := scale(out, tw, th, opaque)
	if !opaque {
		thumb = onWhite(thumb)
	}
	var tb bytes.Buffer
	if err := jpeg.Encode(&tb, thumb, &jpeg.Options{Quality: thumbQuality}); err != nil {
		return Result{}, err
	}
	if tb.Len() > MaxThumbBytes {
		return Result{}, ErrTooLarge
	}
	res.Thumb, res.ThumbW, res.ThumbH = tb.Bytes(), tw, th
	return res, nil
}

func encodeJPEG(img image.Image) ([]byte, error) {
	for _, q := range append([]int{JPEGQuality}, jpegFallback...) {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		if b.Len() <= MaxOutputBytes {
			return b.Bytes(), nil
		}
	}
	return nil, ErrTooLarge
}

func encodePNG(img image.Image) ([]byte, error) {
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// fitSize 按「短边 ≤ MaxShortEdge、长边 ≤ MaxLongEdge」等比缩，不放大。
func fitSize(w, h int) (int, int) {
	short, long := min(w, h), max(w, h)
	s := 1.0
	if short > MaxShortEdge {
		s = float64(MaxShortEdge) / float64(short)
	}
	if float64(long)*s > MaxLongEdge {
		s = float64(MaxLongEdge) / float64(long)
	}
	if s >= 1 {
		return w, h
	}
	return max(1, int(float64(w)*s)), max(1, int(float64(h)*s))
}

// thumbSize 让长边不超过 ThumbEdge。
func thumbSize(w, h int) (int, int) {
	long := max(w, h)
	if long <= ThumbEdge {
		return w, h
	}
	s := float64(ThumbEdge) / float64(long)
	return max(1, int(float64(w)*s)), max(1, int(float64(h)*s))
}

// scale 缩放到 w×h（尺寸相同也复制一份，统一成 RGBA / NRGBA，后面的编码器只见到这两种）。
func scale(src image.Image, w, h int, opaque bool) image.Image {
	r := image.Rect(0, 0, w, h)
	var dst xdraw.Image
	if opaque {
		dst = image.NewRGBA(r)
	} else {
		dst = image.NewNRGBA(r)
	}
	sb := src.Bounds()
	if sb.Dx() == w && sb.Dy() == h {
		xdraw.Draw(dst, r, src, sb.Min, xdraw.Src)
	} else {
		xdraw.CatmullRom.Scale(dst, r, src, sb, xdraw.Src, nil)
	}
	return dst
}

// onWhite 把带透明的图铺到白底上。
func onWhite(src image.Image) image.Image {
	b := src.Bounds()
	dst := image.NewRGBA(b)
	xdraw.Draw(dst, b, image.NewUniform(color.White), image.Point{}, xdraw.Src)
	xdraw.Draw(dst, b, src, b.Min, xdraw.Over)
	return dst
}

// isOpaque 报告图片有没有透明像素。JPEG 解码出来的类型自带 Opaque；其余按像素扫。
func isOpaque(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}
