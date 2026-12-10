package epay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
)

// 假的链上收银台：submit.php 302 到 /pay/checkout-counter/<id>，/pay/checkout-counter-resp/<id> 给付款信息。
func onChainServerExp(t *testing.T, status string, expMs int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/payments/epay/v1/order/create-transaction/submit.php", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") == "usdt.plain" {
			http.Error(w, "upstream down\nretry later", http.StatusBadGateway)
			return
		}
		if r.URL.Query().Get("type") != "usdt.polygon" {
			http.Error(w, `{"status_code":10009,"message":"param parse error"}`, http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/pay/checkout-counter/T20261105abc", http.StatusFound)
	})
	mux.HandleFunc("/pay/checkout-counter-resp/T20261105abc", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status_code":200,"message":"success","data":{"trade_id":"T20261105abc","actual_amount":2.7581,"token":"usdt","network":"Polygon","receive_address":"0xAbC0000000000000000000000000000000000001","status":` + status + `,"expiration_time":` + strconv.FormatInt(expMs, 10) + `}}`))
	})
	return httptest.NewServer(mux)
}

func newOnChain(t *testing.T, srv *httptest.Server) *Provider {
	t.Helper()
	p, err := New(Config{BaseURL: srv.URL, MerchantID: "1001", Key: "k", SubmitPath: "/payments/epay/v1/order/create-transaction/submit.php", AllowPrivateHost: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOnChainCreateReturnsDisplay(t *testing.T) {
	exp := time.Now().Add(10 * time.Minute).UnixMilli()
	srv := onChainServerExp(t, "1", exp)
	defer srv.Close()
	p := newOnChain(t, srv)

	resp, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "AO1", Amount: decimal.RequireFromString("20.00"), Subject: "x", Method: "usdt.polygon", NotifyURL: "https://a.example.com/n", ReturnURL: "https://a.example.com/r"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Display == nil {
		t.Fatal("链上 USDT 应带页内付款信息")
	}
	d := resp.Display
	if d.Address != "0xAbC0000000000000000000000000000000000001" || d.Amount != "2.7581" || d.Token != "USDT" || d.Network != "polygon" || d.Expired {
		t.Fatalf("付款信息不符: %+v", d)
	}
	if d.ExpiresAt.UnixMilli() != exp {
		t.Errorf("到期时间不符: %v", d.ExpiresAt)
	}
	if !strings.HasSuffix(resp.RedirectURL, "/pay/checkout-counter/T20261105abc") {
		t.Errorf("收银台信息不符: %q", resp.RedirectURL)
	}
	// 复用意图时按收银台地址重取
	again, err := p.PaymentDisplay(context.Background(), resp.RedirectURL)
	if err != nil || again.Amount != "2.7581" {
		t.Fatalf("重取失败: %+v %v", again, err)
	}
}

func TestOnChainGatewayRefusal(t *testing.T) {
	srv := onChainServerExp(t, "1", time.Now().Add(time.Minute).UnixMilli())
	defer srv.Close()
	p := newOnChain(t, srv)
	_, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "AO1", Amount: decimal.RequireFromString("20.00"), Subject: "x", Method: "usdt.tron", NotifyURL: "https://a.example.com/n"})
	if err == nil || !strings.Contains(err.Error(), "param parse error") {
		t.Fatalf("渠道拒绝时应带渠道原话，得到 %v", err)
	}
	// 不是 JSON：原话为空，日志用的错误里仍有截短的响应体（换行折成空格）
	_, err = p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "AO2", Amount: decimal.RequireFromString("20.00"), Subject: "x", Method: "usdt.plain", NotifyURL: "https://a.example.com/n"})
	if err == nil || !strings.Contains(err.Error(), `"upstream down retry later"`) {
		t.Fatalf("非 JSON 的拒绝应在日志错误里带响应体，得到 %v", err)
	}
}

func TestOnChainExpiredAndForeignHost(t *testing.T) {
	srv := onChainServerExp(t, "3", time.Now().Add(-time.Minute).UnixMilli())
	defer srv.Close()
	p := newOnChain(t, srv)
	d, err := p.PaymentDisplay(context.Background(), srv.URL+"/pay/checkout-counter/T20261105abc")
	if err != nil || !d.Expired {
		t.Fatalf("状态 3 应判超时: %+v %v", d, err)
	}
	for _, bad := range []string{"https://evil.example.com/pay/checkout-counter/T20261105abc", srv.URL + "/other/T1", srv.URL + "/pay/checkout-counter/../x"} {
		if _, err := p.PaymentDisplay(context.Background(), bad); err == nil {
			t.Errorf("%q 应被拒绝", bad)
		}
	}
}

func TestNonUSDTStaysRedirect(t *testing.T) {
	srv := onChainServerExp(t, "1", time.Now().Add(time.Minute).UnixMilli())
	defer srv.Close()
	p := newOnChain(t, srv)
	resp, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "AO1", Amount: decimal.RequireFromString("20.00"), Subject: "x", Method: "alipay", NotifyURL: "https://a.example.com/n"})
	if err != nil || resp.Display != nil || !strings.Contains(resp.RedirectURL, "type=alipay") {
		t.Fatalf("非 USDT 照旧给跳转地址: %+v %v", resp, err)
	}
}

// 普通方式的意图被复用时，service 拿它存的 submit.php 地址来重取：这不是故障，回 ErrNoDisplay、不联网。
func TestNonUSDTPaymentDisplayIsNoDisplay(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	p := newOnChain(t, srv)
	resp, err := p.CreatePayment(context.Background(), provider.CreateRequest{OutTradeNo: "AO2", Amount: decimal.RequireFromString("37.50"), Subject: "x", Method: "wxpay", NotifyURL: "https://a.example.com/n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.PaymentDisplay(context.Background(), resp.RedirectURL); !errors.Is(err, provider.ErrNoDisplay) {
		t.Fatalf("普通方式的跳转地址应回 ErrNoDisplay，实际 %v", err)
	}
	if hits != 0 {
		t.Fatalf("不该向渠道发请求，实际 %d 次", hits)
	}
	// 渠道主机上的别的路径仍是格式不认识，不能顺带放过
	if _, err := p.PaymentDisplay(context.Background(), srv.URL+"/other/T1"); err == nil || errors.Is(err, provider.ErrNoDisplay) {
		t.Fatalf("别的路径应报格式不认识，实际 %v", err)
	}
}
