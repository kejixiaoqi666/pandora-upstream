package service

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
)

// 链上付款：同一张单在渠道锁定期内再点付款复用同一个地址（带同一张二维码）；锁定期过了再点，
// 作废旧意图、用「订单号-2」重新建单，拿到新地址和新二维码（用户端 U 批次「过期后重新获取地址」靠这条）。
func TestOnChainPayAfterExpiryGetsNewAddress(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	code := "epay-" + uuid.New().String()[:8]
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code: code, Adapter: AdapterEpay,
		ProviderSettings: ProviderSettings{
			DisplayName: "USDT 收款", BaseURL: "https://gm.example.test",
			Methods: []string{"usdt.polygon"}, DefaultMethod: "usdt.polygon",
			MerchantID: epayTestPid, Key: epayTestKey,
		},
	}); err != nil {
		t.Fatal(err)
	}
	// 假网关：每个商户单号给一个不同的地址，锁定 10 分钟
	var created []string
	mux := http.NewServeMux()
	mux.HandleFunc("/submit.php", func(w http.ResponseWriter, r *http.Request) {
		no := strings.ReplaceAll(r.URL.Query().Get("out_trade_no"), "-", "_")
		created = append(created, no)
		http.Redirect(w, r, "/pay/checkout-counter/"+no, http.StatusFound)
	})
	mux.HandleFunc("/pay/checkout-counter-resp/", func(w http.ResponseWriter, r *http.Request) {
		no := strings.TrimPrefix(r.URL.Path, "/pay/checkout-counter-resp/")
		_, _ = w.Write([]byte(`{"status_code":200,"data":{"actual_amount":1.38,"token":"usdt","network":"polygon","receive_address":"0x` + no +
			`","status":1,"expiration_time":` + strconv.FormatInt(time.Now().Add(10*time.Minute).UnixMilli(), 10) + `}}`))
	})
	gw := httptest.NewServer(mux)
	defer gw.Close()
	if err := e.exec(ctx, `UPDATE payment_providers SET base_url = ?, allow_private_host = true, accepting_new = true WHERE code = ?`, gw.URL, code); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE feature_switches SET enabled = true, reason = NULL WHERE code = ?`, settingssvc.SwitchReleaseOnchain); err != nil {
		t.Fatal(err)
	}
	e.settings.InvalidateSwitches()

	orderID, orderNo := e.mkOrder(t, ctx, user)
	in := e.intentInput(code, orderID, orderNo, user)
	in.Method = "usdt.polygon"
	first, err := e.svc.CreateIntent(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if first.Display == nil || first.Display.Address != "0x"+orderNo || !strings.HasPrefix(first.DisplayQR, "data:image/png;base64,") {
		t.Fatalf("第一次应带地址与二维码: %+v qr=%.30q", first.Display, first.DisplayQR)
	}

	again, err := e.svc.CreateIntent(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Reused || again.IntentID != first.IntentID || again.Display == nil || again.Display.Address != first.Display.Address || again.DisplayQR != first.DisplayQR {
		t.Fatalf("锁定期内应复用同一个地址: reused=%v %+v", again.Reused, again.Display)
	}

	// 锁定期过了（意图到期时间就是渠道的锁定期限）
	if err := e.exec(ctx, `UPDATE payment_intents SET expires_at = now() - interval '1 minute' WHERE id = ?`, first.IntentID); err != nil {
		t.Fatal(err)
	}
	next, err := e.svc.CreateIntent(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if next.Reused || next.IntentID == first.IntentID || next.OutTradeNo != orderNo+"-2" {
		t.Fatalf("过期后应新建意图: reused=%v out=%q", next.Reused, next.OutTradeNo)
	}
	if next.Display == nil || next.Display.Address != "0x"+orderNo+"_2" || next.DisplayQR == "" || next.DisplayQR == first.DisplayQR {
		t.Fatalf("过期后应给新地址与新二维码: %+v", next.Display)
	}
	var oldStatus string
	if err := e.row(ctx, `SELECT status FROM payment_intents WHERE id = ?`, first.IntentID).Scan(&oldStatus); err != nil {
		t.Fatal(err)
	}
	if oldStatus != string(IntentCancelled) || len(created) != 2 {
		t.Fatalf("旧意图应作废、渠道只建两次单: status=%s created=%v", oldStatus, created)
	}
}
