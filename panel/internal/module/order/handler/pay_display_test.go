package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 链上付款信息带地址二维码（display.qr）；画不出来（DisplayQR 为空）时 qr 缺席；不是链上的没有 display。
func TestPayResponseDisplayQR(t *testing.T) {
	r := paymentsvc.IntentResult{
		IntentID: uuid.New(), HTTPMethod: "GET", Amount: decimal.RequireFromString("9.90"),
		Display:   &provider.Display{Address: "TQ0000example", Amount: "1.38", Token: "USDT", Network: "tron", ExpiresAt: time.Now().Add(time.Minute)},
		DisplayQR: "data:image/png;base64,AAAA",
	}
	render := func(r paymentsvc.IntentResult) string {
		t.Helper()
		out, err := payFrom(r)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := render(r); !strings.Contains(got, `"qr":"data:image/png;base64,AAAA"`) {
		t.Fatalf("应带 qr: %s", got)
	}
	r.DisplayQR = ""
	if got := render(r); strings.Contains(got, `"qr"`) || !strings.Contains(got, `"address":"TQ0000example"`) {
		t.Fatalf("没画出二维码时 qr 应缺席、地址照给: %s", got)
	}
	r.Display = nil
	if got := render(r); strings.Contains(got, `"display"`) {
		t.Fatalf("非链上不应有 display: %s", got)
	}
}
