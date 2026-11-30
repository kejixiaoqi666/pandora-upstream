package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"go.uber.org/zap"
)

// displayQRSize 是链上收款地址二维码的边长（像素），与两步验证 setup 的二维码同尺寸。
const displayQRSize = 240

// displayQR 把链上收款地址画成二维码（data:image/png;base64,…），用户端直接放进 <img>，不另装二维码库。
// 内容只放地址本身：各家钱包都认裸地址，带金额的 URI 写法各链各钱包不一致。画不出来记 Warn、返回空串，不拦付款。
func displayQR(ctx context.Context, d *provider.Display) string {
	if d == nil || d.Address == "" {
		return ""
	}
	code, err := qr.Encode(d.Address, qr.M, qr.Auto)
	if err == nil {
		code, err = barcode.Scale(code, displayQRSize, displayQRSize)
	}
	var buf bytes.Buffer
	if err == nil {
		err = png.Encode(&buf, code)
	}
	if err != nil {
		plog.From(ctx).Warn("链上收款地址二维码生成失败", zap.Error(err))
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}
