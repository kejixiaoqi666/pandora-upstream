// Package coinbase 实现 Coinbase Commerce 支付适配器（Xboard 自带的 Coinbase 网关同一家）。
//
// 流程：POST {base}/charges 建 charge（固定法币价 fixed_price，币种 CNY），返回托管收银台 hosted_url，用户在上面选币种与链付款；
// Webhook 在 Coinbase Commerce 后台 Settings → Webhook subscriptions 里配置，签名是请求头
// X-CC-Webhook-Signature = hex(HMAC-SHA256(Webhook 共享密钥, 原始请求体))。
//
// 与 Xboard 的差别：Xboard 只验签，凡是带签名的事件（含 charge:created、charge:pending）一律当成已付款；
// 这里和 BTCPay 一样把回调只当「有变化」的提醒，金额与状态一律以按 charge code 回查的结果为准，
// 只有时间线最后一条是 COMPLETED 才算已付；UNRESOLVED（少付、多付、迟付）、RESOLVED（人工处理过）都不自动入账。
// Coinbase 没有按商户单号查 charge 的接口，所以不支持主动查单（QueryPayment 返回 ErrNotSupported）。
package coinbase

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
	"github.com/shopspring/decimal"
)

// DefaultBaseURL 是 Coinbase Commerce 的官方接口地址；后台留空就用它。
const DefaultBaseURL = "https://api.commerce.coinbase.com"

const apiVersion = "2018-03-22"

var chargeCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Config 是 Coinbase Commerce 接入配置。
type Config struct {
	BaseURL          string // 留空用官方地址
	APIKey           string // 商户 API Key，不得落日志
	WebhookSecret    string // Webhook 共享密钥，不得落日志
	AllowPrivateHost bool   // 只用于本地联调：允许 http 与内网地址
}

// Provider 是 Coinbase Commerce 渠道适配器。
type Provider struct {
	cfg    Config
	client *http.Client
	base   string
}

var _ provider.Provider = (*Provider)(nil)

// New 构造适配器。
func New(cfg Config) (*Provider, error) {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.WebhookSecret = strings.TrimSpace(cfg.WebhookSecret)
	if cfg.APIKey == "" || cfg.WebhookSecret == "" {
		return nil, errors.New("coinbase: 缺少 API Key 或 Webhook 密钥")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("coinbase: 接口地址非法")
	}
	if u.Scheme != "https" && (!cfg.AllowPrivateHost || u.Scheme != "http") {
		return nil, errors.New("coinbase: 接口地址必须使用 https")
	}
	cfg.BaseURL = base
	return &Provider{cfg: cfg, client: safehttp.Client(cfg.AllowPrivateHost), base: base}, nil
}

type price struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

type timelineEntry struct {
	Status  string `json:"status"`
	Context string `json:"context"`
}

type charge struct {
	ID        string `json:"id"`
	Code      string `json:"code"`
	HostedURL string `json:"hosted_url"`
	Pricing   struct {
		Local price `json:"local"`
	} `json:"pricing"`
	Metadata struct {
		OutTradeNo string `json:"outTradeNo"`
	} `json:"metadata"`
	Timeline []timelineEntry `json:"timeline"`
}

type chargeEnvelope struct {
	Data charge `json:"data"`
}

type webhookEvent struct {
	Event struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Code string `json:"code"`
		} `json:"data"`
	} `json:"event"`
}

func (p *Provider) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("coinbase: 编码请求体失败: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, rd)
	if err != nil {
		return fmt.Errorf("coinbase: 构造请求失败: %w", plog.StripURL(err))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CC-Api-Key", p.cfg.APIKey)
	req.Header.Set("X-CC-Version", apiVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("coinbase: 请求失败: %w", plog.StripURL(err))
	}
	defer resp.Body.Close()
	// 建 charge 回 201，查询回 200
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		body, _ := safehttp.ReadBody(resp.Body)
		return &provider.HTTPError{
			Text:   fmt.Sprintf("coinbase: %s %s 返回 HTTP %d", method, labelPath(path), resp.StatusCode),
			Status: resp.StatusCode, Message: provider.GatewayMessage(body),
		}
	}
	data, err := safehttp.ReadBody(resp.Body)
	if err != nil {
		return fmt.Errorf("coinbase: 读取响应失败: %w", err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("coinbase: 响应不是合法 JSON: %w", err)
	}
	return nil
}

// Ping 用当前 API Key 列一条 charge，能列出来就算连通。
func (p *Provider) Ping(ctx context.Context) (string, error) {
	var out json.RawMessage
	return "", p.do(ctx, http.MethodGet, "/charges?limit=1", nil, &out)
}

// labelPath 错误信息里用不含 charge code 的路径名。
func labelPath(path string) string {
	if strings.HasPrefix(path, "/charges/") {
		return "/charges/{code}"
	}
	return path
}

func (p *Provider) validateHostedURL(link string) error {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Host == "" {
		return errors.New("coinbase: 收银台链接非法")
	}
	if u.Scheme != "https" && (!p.cfg.AllowPrivateHost || u.Scheme != "http") {
		return errors.New("coinbase: 收银台链接非法")
	}
	return nil
}

// CreatePayment 建 charge 并返回托管收银台链接。
func (p *Provider) CreatePayment(ctx context.Context, req provider.CreateRequest) (provider.CreateResponse, error) {
	if !req.Amount.IsPositive() {
		return provider.CreateResponse{}, errors.New("coinbase: 金额必须为正")
	}
	if err := money.Check(req.Amount); err != nil {
		return provider.CreateResponse{}, fmt.Errorf("coinbase: 金额非法: %w", err)
	}
	payload := map[string]any{
		"name":         sanitizeSubject(req.Subject),
		"description":  "订单号 " + req.OutTradeNo,
		"pricing_type": "fixed_price",
		"local_price":  price{Amount: money.FormatProvider(req.Amount), Currency: provider.FiatCurrency},
		"metadata":     map[string]string{"outTradeNo": req.OutTradeNo},
	}
	if strings.TrimSpace(req.ReturnURL) != "" {
		payload["redirect_url"] = req.ReturnURL
	}

	var env chargeEnvelope
	if err := p.do(ctx, http.MethodPost, "/charges", payload, &env); err != nil {
		return provider.CreateResponse{}, err
	}
	c := env.Data
	if !chargeCodePattern.MatchString(c.Code) {
		return provider.CreateResponse{}, errors.New("coinbase: charge code 非法")
	}
	if err := p.validateHostedURL(c.HostedURL); err != nil {
		return provider.CreateResponse{}, err
	}
	echo, err := money.ParseProvider(c.Pricing.Local.Amount)
	if err != nil {
		return provider.CreateResponse{}, fmt.Errorf("coinbase: charge 金额非法: %w", err)
	}
	if !echo.Equal(req.Amount) || !strings.EqualFold(strings.TrimSpace(c.Pricing.Local.Currency), provider.FiatCurrency) {
		return provider.CreateResponse{}, errors.New("coinbase: charge 金额或币种与请求不符")
	}
	return provider.CreateResponse{HTTPMethod: http.MethodGet, RedirectURL: c.HostedURL, ProviderRef: c.Code}, nil
}

// verifySignature 校验 X-CC-Webhook-Signature：hex 的 HMAC-SHA256，常量时间比较。
func verifySignature(secret string, body []byte, header string) bool {
	got, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(header)))
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// statusOf 取时间线上最后一条的状态：只有 COMPLETED 算已付；EXPIRED、CANCELED 算失败；
// UNRESOLVED、RESOLVED、PENDING、NEW 一律不自动入账（少付、多付、迟付与人工处理都要人看）。
func statusOf(tl []timelineEntry) (st provider.Status, last string) {
	if len(tl) == 0 {
		return provider.StatusPending, ""
	}
	last = strings.ToUpper(strings.TrimSpace(tl[len(tl)-1].Status))
	switch last {
	case "COMPLETED":
		return provider.StatusSucceeded, last
	case "EXPIRED", "CANCELED":
		return provider.StatusFailed, last
	}
	return provider.StatusPending, last
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func unsigned(code string) provider.Notification {
	return provider.Notification{SignatureVerified: false, PaymentRef: truncate(code, 128), Raw: map[string]string{}}
}

// ParseNotification 验签 Webhook 并按 charge code 回查归一化通知。
func (p *Provider) ParseNotification(ctx context.Context, in provider.Inbound) (provider.Notification, error) {
	if in.Method != http.MethodPost {
		return provider.Notification{}, fmt.Errorf("coinbase: 不支持的请求方法 %s", in.Method)
	}
	var ev webhookEvent
	parseOK := json.Unmarshal(in.Body, &ev) == nil
	if !verifySignature(p.cfg.WebhookSecret, in.Body, in.Header.Get("X-CC-Webhook-Signature")) {
		code := ""
		if parseOK {
			code = ev.Event.Data.Code
		}
		return unsigned(code), nil
	}
	if !parseOK {
		return provider.Notification{}, errors.New("coinbase: Webhook 请求体不是合法 JSON")
	}
	code := ev.Event.Data.Code
	if !chargeCodePattern.MatchString(code) {
		return provider.Notification{}, errors.New("coinbase: charge code 非法")
	}

	var env chargeEnvelope
	if err := p.do(ctx, http.MethodGet, "/charges/"+url.PathEscape(code), nil, &env); err != nil {
		return provider.Notification{}, err
	}
	c := env.Data
	if c.Code != code {
		return provider.Notification{}, errors.New("coinbase: 回查 charge code 不一致")
	}
	if strings.TrimSpace(c.Metadata.OutTradeNo) == "" {
		return provider.Notification{}, errors.New("coinbase: charge 缺少 outTradeNo")
	}
	amount, err := parseLocal(c)
	if err != nil {
		return provider.Notification{}, err
	}
	st, last := statusOf(c.Timeline)

	return provider.Notification{
		// 同一个 charge 同一个状态只入一次：回调重发、同状态的多个事件都落到同一个键
		EventID:           c.Code + ":" + last,
		PaymentRef:        c.Code,
		OutTradeNo:        c.Metadata.OutTradeNo,
		Amount:            amount,
		Fee:               money.Zero,
		Status:            st,
		SignatureVerified: true,
		Raw: map[string]string{
			"source":       "webhook",
			"event_type":   truncate(ev.Event.Type, 64),
			"event_id":     truncate(ev.Event.ID, 64),
			"charge_code":  c.Code,
			"charge_id":    truncate(c.ID, 64),
			"out_trade_no": c.Metadata.OutTradeNo,
			"status":       last,
			"amount":       c.Pricing.Local.Amount,
			"currency":     c.Pricing.Local.Currency,
		},
	}, nil
}

func parseLocal(c charge) (decimal.Decimal, error) {
	amount, err := money.ParseProvider(c.Pricing.Local.Amount)
	if err != nil {
		return decimal.Zero, fmt.Errorf("coinbase: charge 金额非法: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(c.Pricing.Local.Currency), provider.FiatCurrency) {
		return decimal.Zero, fmt.Errorf("coinbase: charge 币种 %q 不受支持", c.Pricing.Local.Currency)
	}
	return amount, nil
}

// NotificationAck 回 Coinbase 期望的状态码：2xx 即收下，否则它会重发。
func (p *Provider) NotificationAck(in provider.AckInput) provider.AckOutput {
	switch {
	case in.OK():
		return provider.AckOutput{HTTPStatus: http.StatusOK, ContentType: "application/json", Body: []byte(`{"ok":true}`)}
	case !in.SignatureValid:
		return provider.AckOutput{HTTPStatus: http.StatusUnauthorized, ContentType: "application/json", Body: []byte(`{"ok":false}`)}
	default:
		return provider.AckOutput{HTTPStatus: http.StatusInternalServerError, ContentType: "application/json", Body: []byte(`{"ok":false}`)}
	}
}

// QueryPayment 不支持：Coinbase Commerce 没有按商户单号查 charge 的接口（只能按 code 查，而 code 只在回调里拿到）。
func (p *Provider) QueryPayment(context.Context, string) (provider.QueryResult, error) {
	return provider.QueryResult{}, provider.ErrNotSupported
}

func sanitizeSubject(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" {
		s = "订单付款"
	}
	if r := []rune(s); len(r) > 64 {
		s = string(r[:64])
	}
	return s
}
