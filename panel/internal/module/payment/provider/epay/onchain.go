package epay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// 链上 USDT（GMPay / Epusdt 的易支付兼容入口）：它的 submit.php 不出付款页，而是 302 到
// /pay/checkout-counter/<trade_id>。用户端要在自己的页面里显示收款地址与数量，所以建单时由服务端替用户打开 submit.php，
// 拿到 trade_id，再读它公开的 /pay/checkout-counter-resp/<trade_id>（无需签名）取地址、数量、链、到期时间。
// 回调、验签、查单都和别的易支付渠道一样，不变。

// OnChainMethod 报告这个支付方式是不是链上 USDT（selector 形如 usdt.polygon）。
// payment service 也用它：按发布开关决定卖不卖这类方式。
func OnChainMethod(method string) bool { return strings.HasPrefix(method, "usdt") }

var checkoutPath = regexp.MustCompile(`^/pay/checkout-counter/([A-Za-z0-9_-]{1,64})$`)

// 渠道状态：1 等待付款，2 已付，3 已超时，4 还没选链。
const (
	statusWaiting  = "1"
	statusExpired  = "3"
	statusNoChoice = "4"
)

var _ provider.Displayer = (*Provider)(nil)

// createOnChain 替用户打开 submit.php，拿到收银台地址与页内显示用的付款信息。
func (p *Provider) createOnChain(ctx context.Context, submitURL string) (provider.CreateResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, submitURL, nil)
	if err != nil {
		return provider.CreateResponse{}, fmt.Errorf("epay: 构造链上建单请求失败: %w", plog.StripURL(err))
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return provider.CreateResponse{}, fmt.Errorf("epay: 链上建单请求失败: %w", plog.StripURL(err))
	}
	defer resp.Body.Close()

	body, err := safehttp.ReadBody(resp.Body)
	if err != nil {
		return provider.CreateResponse{}, fmt.Errorf("epay: 读取链上建单响应失败: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return provider.CreateResponse{}, fmt.Errorf("epay: 链上建单被拒（HTTP %d）: %s", resp.StatusCode, gatewayMessage(body))
	}

	checkout, _, err := p.checkoutURL(resp.Header.Get("Location"))
	if err != nil {
		return provider.CreateResponse{}, err
	}
	d, err := p.PaymentDisplay(ctx, checkout)
	if err != nil {
		return provider.CreateResponse{}, err
	}
	return provider.CreateResponse{
		HTTPMethod:  http.MethodGet,
		RedirectURL: checkout,
		FormFields:  map[string]string{},
		// 不存 ProviderRef：回调里的 trade_no 是不是这个 trade_id 没有真实收款验证过，存了对不上会整笔拒收
		Display: &d,
	}, nil
}

// checkoutURL 把渠道给的跳转地址规整成绝对的收银台地址；主机必须就是配置的渠道主机，路径必须是 /pay/checkout-counter/<id>。
func (p *Provider) checkoutURL(location string) (string, string, error) {
	base, err := url.Parse(p.cfg.BaseURL)
	if err != nil {
		return "", "", fmt.Errorf("epay: BaseURL 非法: %w", err)
	}
	loc, err := url.Parse(location)
	if err != nil || location == "" {
		return "", "", errors.New("epay: 链上建单没有给收银台地址")
	}
	abs := base.ResolveReference(loc)
	if abs.Host != base.Host {
		return "", "", errors.New("epay: 链上收银台不在配置的渠道主机上")
	}
	m := checkoutPath.FindStringSubmatch(abs.Path)
	if m == nil {
		return "", "", errors.New("epay: 链上收银台地址格式不认识")
	}
	abs.RawQuery, abs.Fragment = "", ""
	return abs.String(), m[1], nil
}

type checkoutResp struct {
	StatusCode int    `json:"status_code"`
	Message    string `json:"message"`
	Data       struct {
		ActualAmount   json.Number `json:"actual_amount"`
		Token          string      `json:"token"`
		Network        string      `json:"network"`
		ReceiveAddress string      `json:"receive_address"`
		Status         json.Number `json:"status"`
		// 毫秒
		ExpirationTime json.Number `json:"expiration_time"`
	} `json:"data"`
}

// PaymentDisplay 按建单时的收银台地址重新取一次付款信息。
func (p *Provider) PaymentDisplay(ctx context.Context, redirectURL string) (provider.Display, error) {
	_, tradeID, err := p.checkoutURL(redirectURL)
	if err != nil {
		return provider.Display{}, err
	}
	endpoint := p.cfg.BaseURL + "/pay/checkout-counter-resp/" + tradeID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return provider.Display{}, fmt.Errorf("epay: 构造收银台数据请求失败: %w", plog.StripURL(err))
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return provider.Display{}, fmt.Errorf("epay: 取收银台数据失败: %w", plog.StripURL(err))
	}
	defer resp.Body.Close()
	body, err := safehttp.ReadBody(resp.Body)
	if err != nil {
		return provider.Display{}, fmt.Errorf("epay: 读取收银台数据失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return provider.Display{}, fmt.Errorf("epay: 收银台数据返回 HTTP %d: %s", resp.StatusCode, gatewayMessage(body))
	}
	var cr checkoutResp
	if err := json.Unmarshal(body, &cr); err != nil {
		return provider.Display{}, fmt.Errorf("epay: 收银台数据不是合法 JSON: %w", err)
	}
	d := cr.Data
	if cr.StatusCode != http.StatusOK || d.ReceiveAddress == "" || d.ActualAmount.String() == "" || d.Status.String() == statusNoChoice {
		return provider.Display{}, fmt.Errorf("epay: 收银台还没有可用的收款信息: %s", cr.Message)
	}
	out := provider.Display{
		Address: d.ReceiveAddress,
		Amount:  d.ActualAmount.String(),
		Token:   strings.ToUpper(d.Token),
		Network: strings.ToLower(d.Network),
		Expired: d.Status.String() == statusExpired,
	}
	if ms, err := d.ExpirationTime.Int64(); err == nil && ms > 0 {
		out.ExpiresAt = time.UnixMilli(ms)
		if out.ExpiresAt.Before(time.Now()) && d.Status.String() == statusWaiting {
			out.Expired = true
		}
	}
	return out, nil
}

// gatewayMessage 取渠道错误正文里的 message（JSON）或前 80 个字，给日志用。
func gatewayMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
		Msg     string `json:"msg"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.Message != "" {
			return e.Message
		}
		if e.Msg != "" {
			return e.Msg
		}
	}
	s := strings.TrimSpace(string(body))
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80])
	}
	return s
}
