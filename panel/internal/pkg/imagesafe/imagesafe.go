// Package imagesafe 核对用户上传的图片，把它变成可以放心保存和下发的字节——不解码、不重新编码。
//
// 缩放、压缩、出缩略图都在浏览器里做完（前端 ui/image-compress：Squoosh 编码器出 WebP），面板只做线性扫描的轻活：
// 按文件头认格式（只认 JPEG、PNG、WebP），按块结构重新拼一遍字节，只留出图必需的块——
// EXIF（含 GPS）、XMP、ICC、PNG 文本块、注释段、文件尾夹带的任何数据都不会留下；再按文件头读尺寸核对上限。
// 每张只花几十微秒、不分配像素缓冲，人多或有人恶意狂传也压不垮面板（上传另有按账号限流）。
//
// 带 EXIF 方向（2–8）的 JPEG 拒收：剥掉 EXIF 后图会躺倒，浏览器端出的图像素已经摆正、不带 EXIF，
// 只有绕过前端直接传原图才会碰到。动图（APNG 的动画块、WebP 的 ANIM）只留第一帧或拒收。
package imagesafe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/webp"
)

// 格式。下载时原样作 Content-Type。
const (
	MimeJPEG = "image/jpeg"
	MimePNG  = "image/png"
	MimeWebP = "image/webp"
)

// 上限。改了要同步迁移 00136 / 00216 的 CHECK（byte_size、thumb_size、宽高）与前端（ui/image-plan、image-canvas）。
const (
	// MaxBytes 是一张图的上限（前端压到 1.5 MB 以内，这里留余量）
	MaxBytes = 3 << 20
	// MaxShortEdge、MaxLongEdge 是图的尺寸上限：短边不超过 2000，长边不超过 10000（手机长截图要保住宽度）
	MaxShortEdge = 2000
	MaxLongEdge  = 10000
	// MaxThumbBytes、MaxThumbEdge 是缩略图的上限（前端出长边 400；给高分屏留到 800）
	MaxThumbBytes = 512 << 10
	MaxThumbEdge  = 800
)

// Limits 是一次核对的上限。
type Limits struct {
	Bytes     int
	ShortEdge int
	LongEdge  int
}

// Image 是图本身的上限；Thumb 是缩略图的。
var (
	Image = Limits{Bytes: MaxBytes, ShortEdge: MaxShortEdge, LongEdge: MaxLongEdge}
	Thumb = Limits{Bytes: MaxThumbBytes, ShortEdge: MaxThumbEdge, LongEdge: MaxThumbEdge}
)

// 错误。调用方据此回 422（格式、尺寸、损坏、方向）或 413（体积）。
var (
	ErrFormat   = errors.New("imagesafe: 只支持 JPEG、PNG、WebP")
	ErrTooLarge = errors.New("imagesafe: 图片体积超过上限")
	ErrTooBig   = errors.New("imagesafe: 图片尺寸超过上限")
	ErrCorrupt  = errors.New("imagesafe: 图片结构不对")
	ErrRotated  = errors.New("imagesafe: 图片带 EXIF 方向，须先在浏览器里摆正")
)

// Result 是核对后的图片：Data 是去掉附加块后的字节。
type Result struct {
	Mime          string
	Data          []byte
	Width, Height int
}

// Sniff 按文件头认格式（JPEG/PNG/WebP），认不出返回空串。只看头几个字节，不解码。
func Sniff(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return MimeJPEG
	case len(b) >= 8 && bytes.Equal(b[:8], pngSig):
		return MimePNG
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return MimeWebP
	}
	return ""
}

// Check 核对一张图。raw 由调用方先按上限限读。
func Check(raw []byte, lim Limits) (Result, error) {
	if len(raw) == 0 {
		return Result{}, ErrFormat
	}
	if len(raw) > lim.Bytes {
		return Result{}, ErrTooLarge
	}
	var (
		mime = Sniff(raw)
		out  []byte
		err  error
	)
	switch mime {
	case MimeJPEG:
		if jpegOrientation(raw) != 1 {
			return Result{}, ErrRotated
		}
		out, err = stripJPEG(raw)
	case MimePNG:
		out, err = stripPNG(raw)
	case MimeWebP:
		out, err = stripWebP(raw)
	default:
		return Result{}, ErrFormat
	}
	if err != nil {
		return Result{}, err
	}
	cfg, err := decodeConfig(mime, out)
	if err != nil {
		return Result{}, ErrCorrupt
	}
	short, long := min(cfg.Width, cfg.Height), max(cfg.Width, cfg.Height)
	if short < 1 || short > lim.ShortEdge || long > lim.LongEdge {
		return Result{}, ErrTooBig
	}
	return Result{Mime: mime, Data: out, Width: cfg.Width, Height: cfg.Height}, nil
}

func decodeConfig(mime string, b []byte) (image.Config, error) {
	r := bytes.NewReader(b)
	switch mime {
	case MimeJPEG:
		return jpeg.DecodeConfig(r)
	case MimePNG:
		return png.DecodeConfig(r)
	default:
		return webp.DecodeConfig(r)
	}
}

// stripJPEG 按段重拼 JPEG：只留解码要用的段（量化表、哈夫曼表、帧头、扫描、重启间隔）和 Adobe 的 APP14
// （决定 CMYK / YCCK 的颜色变换）；APP0–APP13、APP15（JFIF 缩略图、EXIF、XMP、ICC、Photoshop 等）与注释段丢掉，
// EOI 之后的一律不要。
func stripJPEG(b []byte) ([]byte, error) {
	out := make([]byte, 0, len(b))
	out = append(out, 0xFF, 0xD8)
	i := 2
	for {
		if i+1 >= len(b) || b[i] != 0xFF {
			return nil, ErrCorrupt
		}
		m := b[i+1]
		switch {
		case m == 0xFF: // 填充字节
			i++
			continue
		case m == 0xD9:
			return append(out, 0xFF, 0xD9), nil
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7) || m == 0xD8:
			return nil, ErrCorrupt // 扫描数据之外不该出现
		}
		if i+4 > len(b) {
			return nil, ErrCorrupt
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return nil, ErrCorrupt
		}
		if keepJPEGSegment(m) {
			out = append(out, b[i:i+2+n]...)
		}
		i += 2 + n
		if m == 0xDA { // 扫描数据：拷到下一个真正的标记（FF00 是转义、FFD0–FFD7 是重启标记，都算数据）
			j := i
			for ; j+1 < len(b); j++ {
				if b[j] == 0xFF && b[j+1] != 0x00 && (b[j+1] < 0xD0 || b[j+1] > 0xD7) {
					break
				}
			}
			if j+1 >= len(b) {
				return nil, ErrCorrupt
			}
			out = append(out, b[i:j]...)
			i = j
		}
	}
}

func keepJPEGSegment(m byte) bool {
	switch {
	case m == 0xEE: // APP14 Adobe
		return true
	case m >= 0xE0 && m <= 0xEF, m == 0xFE: // 其余 APPn、COM
		return false
	}
	return true
}

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// pngKeep 是留下的 PNG 块：出图必需的与颜色校正；文本、EXIF、ICC、时间、APNG 动画块都丢（动图只剩第一帧）。
var pngKeep = map[string]bool{"IHDR": true, "PLTE": true, "tRNS": true, "IDAT": true, "IEND": true, "gAMA": true, "cHRM": true, "sRGB": true, "sBIT": true}

// stripPNG 按块重拼 PNG，IEND 之后的一律不要。
func stripPNG(b []byte) ([]byte, error) {
	out := append(make([]byte, 0, len(b)), pngSig...)
	i := len(pngSig)
	first := true
	for {
		if i+12 > len(b) {
			return nil, ErrCorrupt
		}
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b)-i-12 {
			return nil, ErrCorrupt
		}
		typ := string(b[i+4 : i+8])
		if first && typ != "IHDR" {
			return nil, ErrCorrupt
		}
		first = false
		end := i + 12 + n
		if pngKeep[typ] {
			out = append(out, b[i:end]...)
		}
		if typ == "IEND" {
			return out, nil
		}
		i = end
	}
}

// WebP 扩展头（VP8X）的标志位。
const (
	vp8xAnim  = 0x02
	vp8xXMP   = 0x04
	vp8xEXIF  = 0x08
	vp8xAlpha = 0x10
	vp8xICC   = 0x20
)

// stripWebP 按块重拼 WebP：只留 VP8X（清掉 ICC、EXIF、XMP 标志）、ALPH 与一个图像块（VP8 或 VP8L），
// 动图拒收；RIFF 声明长度之外的一律不要。
func stripWebP(b []byte) ([]byte, error) {
	size := int(binary.LittleEndian.Uint32(b[4:]))
	if size < 4 || size > len(b)-8 {
		return nil, ErrCorrupt
	}
	body := b[12 : 8+size]
	var chunks [][]byte
	images := 0
	for i := 0; i < len(body); {
		if i+8 > len(body) {
			return nil, ErrCorrupt
		}
		typ := string(body[i : i+4])
		n := int(binary.LittleEndian.Uint32(body[i+4:]))
		if n < 0 || n > len(body)-i-8 {
			return nil, ErrCorrupt
		}
		end := i + 8 + n
		padded := end + n%2
		if padded > len(body) {
			padded = end // 最后一块的填充字节可以缺
		}
		switch typ {
		case "VP8X":
			if n < 10 {
				return nil, ErrCorrupt
			}
			c := append([]byte{}, body[i:padded]...)
			if c[8]&vp8xAnim != 0 {
				return nil, ErrFormat
			}
			c[8] &= vp8xAlpha
			chunks = append(chunks, c)
		case "ALPH":
			chunks = append(chunks, body[i:padded])
		case "VP8 ", "VP8L":
			images++
			chunks = append(chunks, body[i:padded])
		case "ANIM", "ANMF":
			return nil, ErrFormat
		}
		i = padded
	}
	if images != 1 {
		return nil, ErrCorrupt
	}
	total := 4
	for _, c := range chunks {
		total += len(c)
		if len(c)%2 == 1 {
			total++
		}
	}
	out := make([]byte, 0, 8+total)
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(total))
	out = append(out, "WEBP"...)
	for _, c := range chunks {
		out = append(out, c...)
		if len(c)%2 == 1 {
			out = append(out, 0)
		}
	}
	return out, nil
}
