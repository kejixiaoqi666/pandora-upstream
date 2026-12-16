// Package epay 实现「易支付」（EPay / 彩虹易支付）协议适配器。
//
// 该协议是国内聚合支付站点的事实标准，Xboard 等面板普遍对接。
// 协议要点（也是最容易踩坑的地方）：
//
//  1. 金额是**元为单位的十进制字符串**（"9.90"），不是分。全程走 money.FormatProvider / ParseProvider。
//  2. 签名是 MD5：非空参数按名 ASCII 升序拼成 a=1&b=2，末尾**直接**
//     追加商户密钥（不是 &key=xxx），再取 MD5 小写。拼接时**不做 URL 编码**。
//  3. 异步通知是 **GET**，参数在 query string 里。
//  4. 通知处理成功必须回**纯文本 success**；回 JSON 或别的内容渠道会持续重推。
//  5. 协议本身没有事件 ID。幂等键由 trade_no + trade_status 合成。
package epay

import (
	"context"
	"crypto/md5" //nolint:gosec // 易支付协议规定用 MD5 签名，不能换
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

const (
	defaultSubmitPath = "/submit.php"
	defaultAPIPath    = "/api.php"
)

// Config 是单个易支付商户的接入配置。
type Config struct {
	// BaseURL 形如 https://pay.example.com
	BaseURL string
	// MerchantID 即 pid
	MerchantID string
	// Key 是商户密钥，来自信封解密后的凭据，不得落日志
	Key string

	SubmitPath string
	APIPath    string

	// DefaultMethod 是未指定支付方式时使用的类型，如 alipay
	DefaultMethod string

	// AllowPrivateHost 仅用于本地联调（只在开发环境打开）。生产必须为 false，
	// 否则配置一个内网地址就能把服务端当成 SSRF 跳板（SEC-007）。
	AllowPrivateHost bool
}

// Provider 是易支付渠道适配器。
type Provider struct {
	cfg    Config
	client *http.Client
}

var _ provider.Provider = (*Provider)(nil)

// New 构造易支付适配器。
func New(cfg Config) (*Provider, error) {
	if cfg.MerchantID == "" || cfg.Key == "" {
		return nil, errors.New("epay: 缺少商户号或密钥")
	}
	if cfg.SubmitPath == "" {
		cfg.SubmitPath = defaultSubmitPath
	}
	if cfg.APIPath == "" {
		cfg.APIPath = defaultAPIPath
	}
	if cfg.DefaultMethod == "" {
		cfg.DefaultMethod = "alipay"
	}

	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("epay: BaseURL 非法: %q", cfg.BaseURL)
	}
	if u.Scheme != "https" && !cfg.AllowPrivateHost {
		// 查询接口要在 URL 里带明文商户密钥，走 http 等于把密钥公开
		return nil, errors.New("epay: BaseURL 必须使用 https")
	}
	cfg.BaseURL = u.String()

	return &Provider{cfg: cfg, client: safehttp.Client(cfg.AllowPrivateHost)}, nil
}

// CreatePayment 生成收银台跳转信息。
func (p *Provider) CreatePayment(ctx context.Context, req provider.CreateRequest) (provider.CreateResponse, error) {
	if !req.Amount.IsPositive() {
		return provider.CreateResponse{}, errors.New("epay: 金额必须为正")
	}
	if err := money.Check(req.Amount); err != nil {
		return provider.CreateResponse{}, fmt.Errorf("epay: 金额非法: %w", err)
	}

	method := req.Method
	if method == "" {
		method = p.cfg.DefaultMethod
	}

	params := map[string]string{
		"pid":          p.cfg.MerchantID,
		"type":         method,
		"out_trade_no": req.OutTradeNo,
		"notify_url":   req.NotifyURL,
		"return_url":   req.ReturnURL,
		"name":         sanitizeSubject(req.Subject),
		"money":        money.FormatProvider(req.Amount),
	}
	if req.ClientIP != "" {
		params["clientip"] = req.ClientIP
	}

	params["sign"] = Sign(params, p.cfg.Key)
	params["sign_type"] = "MD5"

	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}

	if OnChainMethod(method) {
		return p.createOnChain(ctx, p.cfg.BaseURL+p.cfg.SubmitPath+"?"+q.Encode())
	}

	// 照 Xboard：只给收银台地址（submit.php），由用户端整页跳转过去，不在面板里画付款码
	return provider.CreateResponse{
		HTTPMethod:  http.MethodGet,
		RedirectURL: p.cfg.BaseURL + p.cfg.SubmitPath + "?" + q.Encode(),
		FormFields:  params,
	}, nil
}

// ParseNotification 解析并验签异步通知。
func (p *Provider) ParseNotification(ctx context.Context, in provider.Inbound) (provider.Notification, error) {
	var src url.Values
	switch in.Method {
	// 易支付用 GET 推送；少数二开版本用 POST，两种都接住
	case http.MethodGet:
		src = in.Query
	case http.MethodPost:
		form, err := url.ParseQuery(string(in.Body))
		if err != nil {
			return provider.Notification{}, fmt.Errorf("epay: 解析表单失败: %w", err)
		}
		src = form
		if len(src) == 0 {
			src = in.Query
		}
	default:
		return provider.Notification{}, fmt.Errorf("epay: 不支持的请求方法 %s", in.Method)
	}

	raw := map[string]string{}
	for k := range src {
		raw[k] = src.Get(k)
	}

	if raw["out_trade_no"] == "" || raw["trade_no"] == "" {
		return provider.Notification{}, errors.New("epay: 通知缺少 out_trade_no 或 trade_no")
	}

	amount, err := money.ParseProvider(raw["money"])
	if err != nil {
		return provider.Notification{}, fmt.Errorf("epay: 通知金额非法: %w", err)
	}

	// 商户号必须匹配：否则别人拿自己的易支付账号也能给我们推通知
	merchantOK := raw["pid"] == p.cfg.MerchantID
	signOK := VerifySign(raw, p.cfg.Key)
	// 验完签再去掉 sign：签名值不入库
	delete(raw, "sign")

	status := provider.StatusPending
	switch strings.ToUpper(raw["trade_status"]) {
	case "TRADE_SUCCESS", "SUCCESS":
		status = provider.StatusSucceeded
	case "TRADE_CLOSED", "TRADE_FAILED", "FAILED":
		status = provider.StatusFailed
	case "REFUND", "TRADE_REFUND":
		status = provider.StatusRefunded
	}

	return provider.Notification{
		// 协议没有事件 ID：用 trade_no + 状态合成，同一笔支付的重复通知得到相同的键 → 撞唯一约束 → 幂等
		EventID:           raw["trade_no"] + ":" + strings.ToUpper(raw["trade_status"]),
		PaymentRef:        raw["trade_no"],
		OutTradeNo:        raw["out_trade_no"],
		Amount:            amount,
		Fee:               money.Zero,
		Status:            status,
		Method:            raw["type"],
		Raw:               raw,
		SignatureVerified: signOK && merchantOK,
	}, nil
}

// NotificationAck 返回易支付期望的回执。
func (p *Provider) NotificationAck(in provider.AckInput) provider.AckOutput {
	body := []byte("fail")
	if in.OK() {
		body = []byte("success")
	}
	return provider.AckOutput{
		HTTPStatus:  http.StatusOK,
		ContentType: "text/plain; charset=utf-8",
		Body:        body,
	}
}

type queryResponse struct {
	Code       int         `json:"code"`
	Msg        string      `json:"msg"`
	TradeNo    string      `json:"trade_no"`
	OutTradeNo string      `json:"out_trade_no"`
	Type       string      `json:"type"`
	Money      string      `json:"money"`
	Status     json.Number `json:"status"`
}

// Ping 用商户号与密钥调易支付的商户查询（act=query），code 为 1 算连通。
// 只实现了订单查询的渠道（商户查询回 code≠1，如「不支持的 act」）改走 pingByOrder。
// 响应里有商户资料，只取 msg 作原话，别的不往外带。
func (p *Provider) Ping(ctx context.Context) (string, error) {
	r, err := p.apiCall(ctx, "商户查询", url.Values{"act": {"query"}, "pid": {p.cfg.MerchantID}, "key": {p.cfg.Key}})
	if err != nil || r.code == "1" {
		return r.msg, err
	}
	return p.pingByOrder(ctx, r)
}

// pingByOrder 用订单查询（act=order，查单巡检也用它）核对密钥：真密钥和两把错密钥（真密钥改一位，长度、字符类不变，
// 免得渠道先按格式拒掉）各查同一张不存在的单。两把错密钥的回答（code 与 msg）相同、真密钥的回答与它们不同，才说明渠道
// 核对了这把密钥，算连通；两把错密钥回答不同（msg 里带请求号、时间之类）无从对照，真密钥与它们相同说明真密钥也被当成
// 错的（或渠道不核对），都算没连通。不比对各家的文案：「订单不存在」「密钥错误」的说法每家不一样。
func (p *Provider) pingByOrder(ctx context.Context, query apiReply) (string, error) {
	notVerified := fmt.Errorf("epay: 商户查询未通过（code=%s），订单查询也没能核对商户号与密钥", query.code)
	keys := []string{p.cfg.Key, mutateKey(p.cfg.Key, 1), mutateKey(p.cfg.Key, 2)}
	if keys[1] == "" {
		return query.msg, notVerified
	}
	tradeNo := "ping-" + rand.Text()
	replies := make([]apiReply, len(keys))
	errList := make([]error, len(keys))
	var wg sync.WaitGroup
	for i, key := range keys {
		wg.Go(func() {
			replies[i], errList[i] = p.apiCall(ctx, "订单查询", url.Values{"act": {"order"}, "pid": {p.cfg.MerchantID}, "key": {key}, "out_trade_no": {tradeNo}})
			replies[i].msg = strings.ReplaceAll(replies[i].msg, key, "") // 渠道回显了密钥时不让它造成回答不同
		})
	}
	wg.Wait()
	for _, err := range errList {
		if err != nil {
			return query.msg, err
		}
	}
	if replies[1] != replies[2] || replies[0] == replies[1] {
		return replies[0].msg, notVerified
	}
	return "", nil
}

// mutateKey 把密钥从末尾数第一个字母或数字在同一字符类里往后挪 n 位（n 取 1～5），长度与格式不变：数字仍是数字，
// a～f 仍在 a～f 里（十六进制密钥照样合法），别的字母在本大小写里挪；没有字母数字时回空串。
func mutateKey(key string, n byte) string {
	b := []byte(key)
	for i := len(b) - 1; i >= 0; i-- {
		switch c := b[i]; {
		case c >= '0' && c <= '9':
			b[i] = '0' + (c-'0'+n)%10
		case c >= 'a' && c <= 'f':
			b[i] = 'a' + (c-'a'+n)%6
		case c >= 'A' && c <= 'F':
			b[i] = 'A' + (c-'A'+n)%6
		case c >= 'g' && c <= 'z':
			b[i] = 'g' + (c-'g'+n)%20
		case c >= 'G' && c <= 'Z':
			b[i] = 'G' + (c-'G'+n)%20
		default:
			continue
		}
		return string(b)
	}
	return ""
}

// apiReply 是 api.php 回的 code 与渠道原话。
type apiReply struct{ code, msg string }

// apiCall 向 api.php 发一个只读查询；连不上、非 200、响应不是 JSON 时回错误（原话尽量带上），错误里不带 URL（查询串有商户密钥）。
func (p *Provider) apiCall(ctx context.Context, what string, q url.Values) (apiReply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.BaseURL+p.cfg.APIPath+"?"+q.Encode(), nil)
	if err != nil {
		return apiReply{}, fmt.Errorf("epay: 构造%s请求失败: %w", what, plog.StripURL(err))
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return apiReply{}, fmt.Errorf("epay: %s请求失败: %w", what, plog.StripURL(err))
	}
	defer resp.Body.Close()
	body, _ := safehttp.ReadBody(resp.Body)
	r := apiReply{msg: provider.GatewayMessage(body)}
	if resp.StatusCode != http.StatusOK {
		return r, &provider.HTTPError{Text: fmt.Sprintf("epay: %s返回 HTTP %d", what, resp.StatusCode), Status: resp.StatusCode, Message: r.msg}
	}
	var v struct {
		Code json.Number `json:"code"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return r, fmt.Errorf("epay: %s响应不是合法 JSON", what)
	}
	r.code = v.Code.String()
	return r, nil
}

// QueryPayment 按商户单号向渠道查单。
func (p *Provider) QueryPayment(ctx context.Context, outTradeNo string) (provider.QueryResult, error) {
	q := url.Values{}
	q.Set("act", "order")
	q.Set("pid", p.cfg.MerchantID)
	q.Set("key", p.cfg.Key)
	q.Set("out_trade_no", outTradeNo)

	endpoint := p.cfg.BaseURL + p.cfg.APIPath + "?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		// 错误里可能带完整 URL（含商户密钥）
		return provider.QueryResult{}, fmt.Errorf("epay: 构造查询请求失败: %w", plog.StripURL(err))
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return provider.QueryResult{}, fmt.Errorf("epay: 查询请求失败: %w", plog.StripURL(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return provider.QueryResult{}, fmt.Errorf("epay: 查询返回 HTTP %d", resp.StatusCode)
	}

	body, err := safehttp.ReadBody(resp.Body)
	if err != nil {
		return provider.QueryResult{}, fmt.Errorf("epay: 读取查询响应失败: %w", err)
	}

	var qr queryResponse
	if err := json.Unmarshal(body, &qr); err != nil {
		return provider.QueryResult{}, fmt.Errorf("epay: 查询响应不是合法 JSON: %w", err)
	}
	if qr.Code != 1 {
		return provider.QueryResult{Found: false}, nil
	}
	// 对端回的单号必须是我们问的那一笔：渠道把别的单回过来时按「没找到」处理，不拿去入账
	if qr.OutTradeNo != outTradeNo {
		return provider.QueryResult{Found: false}, nil
	}

	amount, err := money.ParseProvider(qr.Money)
	if err != nil {
		return provider.QueryResult{}, fmt.Errorf("epay: 查询金额非法: %w", err)
	}

	status := provider.StatusPending
	if qr.Status.String() == "1" {
		status = provider.StatusSucceeded
	} else if qr.Status.String() != "0" {
		return provider.QueryResult{}, fmt.Errorf("epay: 查单未返回明确的付款状态")
	}

	return provider.QueryResult{
		Found:      true,
		PaymentRef: qr.TradeNo,
		Amount:     amount,
		Status:     status,
		Method:     qr.Type,
	}, nil
}

// Sign 按易支付规则计算 MD5 签名。
func Sign(params map[string]string, key string) string {
	sum := md5.Sum([]byte(signPayload(params, key))) //nolint:gosec // 协议规定的签名算法
	return hex.EncodeToString(sum[:])
}

func signPayload(params map[string]string, key string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || k == "sign_type" || v == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var sb strings.Builder
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(params[k])
	}
	sb.WriteString(key)
	return sb.String()
}

// VerifySign 校验通知签名。
func VerifySign(params map[string]string, key string) bool {
	got := params["sign"]
	if got == "" {
		return false
	}
	want := Sign(params, key)
	if len(got) != len(want) {
		return false
	}
	var diff byte
	for i := 0; i < len(want); i++ {
		diff |= lower(got[i]) ^ want[i]
	}
	return diff == 0
}

func lower(b byte) byte {
	if b >= 'A' && b <= 'F' {
		return b + ('a' - 'A')
	}
	return b
}

func sanitizeSubject(s string) string {
	s = strings.NewReplacer("&", "＆", "=", "＝", "\n", " ", "\r", " ").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" {
		s = "订单付款"
	}
	r := []rune(s)
	if len(r) > 64 {
		s = string(r[:64])
	}
	return s
}
