package service

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/imagesafe"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 缩略图：带了就核对它；没带且图够小就拿图本身；没带且图太大拒收（只有旧页面或绕过前端才会这样）。
func TestCheckImageThumb(t *testing.T) {
	ctx := context.Background()
	small := testJPEG(t)
	got, err := checkImage(ctx, ImageUpload{Data: small})
	if err != nil || !bytes.Equal(got.Thumb, got.Data) || got.ThumbW != 16 || got.ThumbH != 12 {
		t.Fatalf("没带缩略图应拿图本身：%v %dx%d", err, got.ThumbW, got.ThumbH)
	}
	got, err = checkImage(ctx, ImageUpload{Data: small, Thumb: testPNGAlpha(t)})
	if err != nil || got.ThumbW != 8 || got.Mime != imagesafe.MimeJPEG {
		t.Fatalf("应用带来的缩略图：%v %+v", err, got.ThumbW)
	}
	if _, err := checkImage(ctx, ImageUpload{Data: small, Thumb: []byte("<svg>")}); err == nil {
		t.Fatal("缩略图不是图应拒")
	}
	_, err = checkImage(ctx, ImageUpload{Data: noisyPNG(t, 500, 500)})
	if err == nil || errs.As(err).Fields["file"] != "图片没有在浏览器里处理好，请刷新页面后重新上传" {
		t.Fatalf("大图没带缩略图应拒，得 %v", err)
	}
}

// noisyPNG 画一张随机噪点图：压不动，500×500 的 PNG 约 1 MB，超过缩略图上限。
func noisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(r.Uint32())
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if b.Len() <= imagesafe.MaxThumbBytes {
		t.Fatalf("噪点图只有 %d 字节", b.Len())
	}
	return b.Bytes()
}

// 拒收日志只有字节数与原因：不带内容。
func TestCheckImageRejectLogHasNoContent(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	raw := []byte("<svg onload=alert(1)>SECRET-CONTENT-31.2304N</svg>")
	if _, err := checkImage(ctx, ImageUpload{Data: raw}); err == nil {
		t.Fatal("应拒收")
	}
	if logs.Len() != 1 {
		t.Fatalf("应记一条，得 %d", logs.Len())
	}
	e := logs.All()[0]
	if e.ContextMap()["bytes"] != int64(len(raw)) {
		t.Fatalf("应记字节数：%v", e.ContextMap())
	}
	if all := fmt.Sprint(e.Message, e.ContextMap()); strings.Contains(all, "SECRET") || strings.Contains(all, "svg") {
		t.Fatalf("日志带了内容：%s", all)
	}
}
