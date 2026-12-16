package handler

import (
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/shopspring/decimal"
)

// paymentMethodLabels 是常见渠道内方式的中文名。
var paymentMethodLabels = map[string]string{
	"alipay": "支付宝",
	"wxpay":  "微信支付",
	"qqpay":  "QQ 钱包",
	// 自建 USDT 网关（GMPay）的「币.链」选择器；链名是 GMPay 里的网络名（binance 即 BSC）
	"usdt.binance":  "USDT（BSC）",
	"usdt.polygon":  "USDT（Polygon）",
	"usdt.tron":     "USDT（TRC20）",
	"usdt.solana":   "USDT（Solana）",
	"usdt.ethereum": "USDT（以太坊）",
}

// paymentMethodsResponse 对应 GET /v1/payment-methods。
type paymentMethodsResponse struct {
	Methods []paymentMethodResponse `json:"methods"`
}

// paymentMethodResponse 是用户端可选的一种支付方式。
type paymentMethodResponse struct {
	Provider string `json:"provider"`
	// ProviderName 是渠道的显示名（后台「显示名」），用户端收银台按它分组：先选渠道，再选渠道下的支付类型
	ProviderName string `json:"provider_name"`
	Method       string `json:"method"`
	Label        string `json:"label"`
	FeeFixed     int64  `json:"fee_fixed"`
	FeePercent   string `json:"fee_percent"`
	// MinAmount 渠道最低付款额（分）：订单应付低于它时这个方式付不了。
	MinAmount int64  `json:"min_amount"`
	Fee       *int64 `json:"fee,omitempty"`
	Total     *int64 `json:"total,omitempty"`
}

func paymentMethodFrom(m service.PaymentMethod) (paymentMethodResponse, error) {
	label := m.DisplayName
	if l, ok := paymentMethodLabels[m.Method]; ok {
		label = l
	}
	feeFixed, err := money.ToCents(m.FeeFixed)
	if err != nil {
		return paymentMethodResponse{}, err
	}
	minAmount, err := money.ToCents(m.MinAmount)
	if err != nil {
		return paymentMethodResponse{}, err
	}
	out := paymentMethodResponse{
		Provider: m.Provider, ProviderName: m.DisplayName, Method: m.Method, Label: label,
		FeeFixed: feeFixed, FeePercent: m.FeePercent.StringFixed(2),
		MinAmount: minAmount,
	}
	if m.Fee != nil {
		c, err := money.ToCents(*m.Fee)
		if err != nil {
			return paymentMethodResponse{}, err
		}
		out.Fee = &c
	}
	if m.Total != nil {
		c, err := money.ToCents(*m.Total)
		if err != nil {
			return paymentMethodResponse{}, err
		}
		out.Total = &c
	}
	return out, nil
}

// providerSettingsRequest 是渠道可编辑配置（新建内嵌、编辑单独使用）。
type providerSettingsRequest struct {
	DisplayName      string   `json:"display_name"`
	BaseURL          string   `json:"base_url"`
	SubmitPath       string   `json:"submit_path"`
	APIPath          string   `json:"api_path"`
	Methods          []string `json:"methods"`
	DefaultMethod    string   `json:"default_method"`
	AllowPrivateHost bool     `json:"allow_private_host"`
	MinAmount        int64    `json:"min_amount"`
	FeeFixed         *int64   `json:"fee_fixed"`
	FeePercent       *string  `json:"fee_percent"`
	MerchantID       string   `json:"merchant_id"`
	Key              string   `json:"key"`
	WebhookSecret    string   `json:"webhook_secret"`
	NotifyDomain     string   `json:"notify_domain"`
}

func (r providerSettingsRequest) settings() (service.ProviderSettings, error) {
	out := service.ProviderSettings{
		DisplayName: r.DisplayName, BaseURL: r.BaseURL,
		SubmitPath: r.SubmitPath, APIPath: r.APIPath,
		Methods: r.Methods, DefaultMethod: r.DefaultMethod,
		AllowPrivateHost: r.AllowPrivateHost,
		MinAmount:        money.FromCents(r.MinAmount),
		MerchantID:       r.MerchantID, Key: r.Key,
		WebhookSecret: r.WebhookSecret,
		NotifyDomain:  r.NotifyDomain,
	}
	if r.FeeFixed != nil {
		if *r.FeeFixed < 0 {
			return service.ProviderSettings{}, errs.Invalid(map[string]string{
				"fee_fixed": "固定手续费不能为负",
			})
		}
		d := money.FromCents(*r.FeeFixed)
		out.FeeFixed = &d
	}
	if r.FeePercent != nil {
		s := strings.TrimSpace(*r.FeePercent)
		if strings.ContainsAny(s, "eE") {
			return service.ProviderSettings{}, errs.Invalid(map[string]string{
				"fee_percent": "比例手续费需是数字，如 2.5",
			})
		}
		d, err := decimal.NewFromString(s)
		if err != nil {
			return service.ProviderSettings{}, errs.Invalid(map[string]string{
				"fee_percent": "比例手续费需是数字，如 2.5",
			})
		}
		out.FeePercent = &d
	}
	return out, nil
}

// createProviderRequest 是新建渠道请求体。
type createProviderRequest struct {
	Code    string `json:"code"`
	Adapter string `json:"adapter"`
	providerSettingsRequest
}

// providerWriteResponse 是建、改渠道成功响应。
type providerWriteResponse struct {
	ID                 string `json:"id"`
	Code               string `json:"code"`
	CredentialsChanged bool   `json:"credentials_changed"`
}

func providerWriteFrom(r service.ProviderWriteResult) providerWriteResponse {
	return providerWriteResponse{
		ID: r.ID.String(), Code: r.Code, CredentialsChanged: r.CredentialsChanged,
	}
}

// listProvidersResponse 对应 GET /v1/payment-providers。
type listProvidersResponse struct {
	Providers []providerResponse `json:"providers"`
}

type routingRoleRequest struct {
	RoutingRole string `json:"routing_role"`
}

// providerResponse 是后台渠道卡一行。密钥与 Webhook 密钥只写不读：只有 has_credentials、has_webhook_secret 两个标记与
// key_info、webhook_secret_info（末 4 位与修改记录），
// 没有明文字段（守卫：handler 的 TestListProvidersResponseHasNoSecretFields、service 的 TestListProvidersNeverReturnsSecrets）；
// 商户号不是秘密，照常回显。
type providerResponse struct {
	Routes           []routeResponse `json:"routes,omitempty"`
	RoutingRole      string          `json:"routing_role"`
	ID               string          `json:"id"`
	Code             string          `json:"code"`
	Adapter          string          `json:"adapter"`
	DisplayName      string          `json:"display_name"`
	Enabled          bool            `json:"enabled"`
	AcceptingNew     bool            `json:"accepting_new"`
	HasCredentials   bool            `json:"has_credentials"`
	BaseURL          string          `json:"base_url"`
	SubmitPath       string          `json:"submit_path"`
	APIPath          string          `json:"api_path"`
	Methods          []string        `json:"methods"`
	DefaultMethod    string          `json:"default_method"`
	AllowPrivateHost bool            `json:"allow_private_host"`
	MinAmount        int64           `json:"min_amount"`
	FeeFixed         int64           `json:"fee_fixed"`
	FeePercent       string          `json:"fee_percent"`
	HasWebhookSecret bool            `json:"has_webhook_secret"`
	// KeyInfo、WebhookSecretInfo：已设置时给末 4 位与最近一次修改，没设为 null
	KeyInfo           *secretInfoResponse `json:"key_info"`
	WebhookSecretInfo *secretInfoResponse `json:"webhook_secret_info"`
	MerchantID        string              `json:"merchant_id"`
	NotifyURL         string              `json:"notify_url"`
	NotifyDomain      string              `json:"notify_domain"`
	Today             int64               `json:"today"`
	SuccessRate24h    *float64            `json:"success_rate_24h"`
	LastCallbackAt    *time.Time          `json:"last_callback_at"`
	// DeletedAt、DeletedByEmail 只在已删除（软删）的渠道上有值：列表筛 deleted=1 时显示谁、何时删的
	DeletedAt      *time.Time `json:"deleted_at"`
	DeletedByEmail *string    `json:"deleted_by_email"`
}

// providerDeletedResponse 是删除渠道的回包：mode 是 purge（物理删除）或 soft（用过的，软删并停收新单）。
type providerDeletedResponse struct {
	Deleted bool   `json:"deleted"`
	Mode    string `json:"mode"`
}

// providerDeletePreviewResponse 是删渠道前的预检：会怎么删，支付意图（其中还在等付款的）、收款、回调事件的条数；
// 删不掉时（线下收款是内置渠道）blocked 为真，reason 写原因，fix 是该去哪改（billing.providers = 渠道卡片上关掉）。
type providerDeletePreviewResponse struct {
	Mode           string `json:"mode"`
	Intents        int64  `json:"intents"`
	PendingIntents int64  `json:"pending_intents"`
	Payments       int64  `json:"payments"`
	Events         int64  `json:"events"`
	Blocked        bool   `json:"blocked"`
	Reason         string `json:"reason"`
	Fix            string `json:"fix"`
}

type routeResponse struct {
	Method      string     `json:"method"`
	State       string     `json:"state"`
	Reason      string     `json:"reason"`
	Weight      int        `json:"weight"`
	Samples     int        `json:"samples"`
	Successes   int        `json:"successes"`
	LastIssueAt *time.Time `json:"last_issue_at,omitempty"`
}

func providerFrom(v service.ProviderView) (providerResponse, error) {
	minAmt, err := money.ToCents(v.MinAmount)
	if err != nil {
		return providerResponse{}, err
	}
	methods := v.Methods
	if methods == nil {
		methods = []string{}
	}
	today, err := money.ToCents(v.Today)
	if err != nil {
		return providerResponse{}, err
	}
	feeFixed, err := money.ToCents(v.FeeFixed)
	if err != nil {
		return providerResponse{}, err
	}
	routes := make([]routeResponse, 0, len(v.Routes))
	for _, r := range v.Routes {
		routes = append(routes, routeResponse{Method: r.Method, State: r.State, Reason: r.Reason, Weight: r.Weight, Samples: r.Samples, Successes: r.Successes, LastIssueAt: r.LastIssueAt})
	}
	return providerResponse{
		RoutingRole: v.RoutingRole,
		Routes:      routes,
		ID:          v.ID.String(), Code: v.Code, Adapter: v.Adapter, DisplayName: v.DisplayName,
		Enabled: v.Enabled, AcceptingNew: v.AcceptingNew, HasCredentials: v.HasCredentials,
		BaseURL:    v.BaseURL,
		SubmitPath: v.SubmitPath, APIPath: v.APIPath, Methods: methods,
		DefaultMethod: v.DefaultMethod, AllowPrivateHost: v.AllowPrivateHost,
		MinAmount: minAmt, FeeFixed: feeFixed, FeePercent: v.FeePercent.StringFixed(2),
		HasWebhookSecret: v.HasWebhookSecret, NotifyURL: v.NotifyURL, NotifyDomain: v.NotifyDomain,
		KeyInfo: secretInfoFrom(v.Key), WebhookSecretInfo: secretInfoFrom(v.WebhookSecret),
		MerchantID:     v.MerchantID,
		Today:          today,
		SuccessRate24h: v.SuccessRate24h, LastCallbackAt: v.LastCallbackAt,
		DeletedAt: v.DeletedAt, DeletedByEmail: v.DeletedByEmail,
	}, nil
}

// secretInfoResponse 是一项密钥的末 4 位与最近一次修改（没有明文）。
// last4 在密钥不足 8 个字符时为空串；updated_at、updated_by 在早于这项记录的密钥上为 null，updated_by 是修改人邮箱。
type secretInfoResponse struct {
	Last4     string     `json:"last4"`
	UpdatedAt *time.Time `json:"updated_at"`
	UpdatedBy *string    `json:"updated_by"`
}

func secretInfoFrom(si *service.SecretInfo) *secretInfoResponse {
	if si == nil {
		return nil
	}
	out := &secretInfoResponse{Last4: si.Last4, UpdatedAt: si.UpdatedAt}
	if si.UpdatedByEmail != "" {
		out.UpdatedBy = &si.UpdatedByEmail
	}
	return out
}

// testProviderRequest 是 POST /v1/payment-providers/:code/test 请求体；settings 缺席 = 用已保存的配置。
type testProviderRequest struct {
	Settings *providerSettingsRequest `json:"settings"`
}

// testProviderResponse 是测试连通的结果：连不上也回 200，ok 为 false，reason 是我方的说明，gateway_message 是渠道原话。
type testProviderResponse struct {
	OK             bool   `json:"ok"`
	LatencyMS      int64  `json:"latency_ms"`
	GatewayMessage string `json:"gateway_message"`
	Reason         string `json:"reason"`
}

// toggleProviderRequest 是渠道开关请求体。
type toggleProviderRequest struct {
	Enabled      bool `json:"enabled"`
	AcceptingNew bool `json:"accepting_new"`
}

// toggleProviderResponse 对应 POST .../toggle 成功响应。
type toggleProviderResponse struct {
	OK bool `json:"ok"`
}

// listLatePaymentsResponse 对应 GET /v1/late-payments。
type listLatePaymentsResponse struct {
	Cases         []lateCaseResponse `json:"cases"`
	Total         int64              `json:"total"`
	PendingAmount int64              `json:"pending_amount"`
}

// lateCaseResponse 是挂账列表一行。
type lateCaseResponse struct {
	ID               string     `json:"id"`
	CaseKind         string     `json:"case_kind"`
	Status           string     `json:"status"`
	Amount           int64      `json:"amount"`
	OrderNo          string     `json:"order_no"`
	OrderStatus      string     `json:"order_status"`
	UserID           string     `json:"user_id"`
	UserEmail        string     `json:"user_email"`
	ReceivedAt       time.Time  `json:"received_at"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
	ResolutionReason *string    `json:"resolution_reason,omitempty"`
}

func lateCaseFrom(c service.LateCase) (lateCaseResponse, error) {
	amt, err := money.ToCents(c.Amount)
	if err != nil {
		return lateCaseResponse{}, err
	}
	return lateCaseResponse{
		ID: c.ID.String(), CaseKind: string(c.Kind), Status: string(c.Status),
		Amount:  amt,
		OrderNo: c.OrderNo, OrderStatus: c.OrderStatus,
		UserID: c.UserID.String(), UserEmail: c.UserEmail,
		ReceivedAt: c.ReceivedAt,
		ResolvedAt: c.ResolvedAt, ResolutionReason: c.ResolutionReason,
	}, nil
}

// applyLatePaymentRequest 是挂账转入余额请求体。
type applyLatePaymentRequest struct {
	Reason string `json:"reason"`
}

// applyLatePaymentResponse 对应转入余额成功响应。
type applyLatePaymentResponse struct {
	LedgerTxnID string `json:"ledger_txn_id"`
}

// paymentSettingsResponse 对应 GET/PUT /v1/payment-settings。
type paymentSettingsResponse struct {
	NotifyBaseURL string `json:"notify_base_url"` // 存下的回调地址前缀；空 = 用站点地址
	EffectiveBase string `json:"effective_base"`  // 实际生效的前缀
	SiteURL       string `json:"public_base_url"` // 当前生效的站点地址（后台主域名，留空时是安装时的地址）；字段名沿用，前端不改
}

// paymentSettingsRequest 是 PUT /v1/payment-settings 请求体。
type paymentSettingsRequest struct {
	NotifyBaseURL string `json:"notify_base_url"`
}

// reorderProvidersRequest 是渠道排序请求体：全部渠道代码，按想要的显示顺序。
type reorderProvidersRequest struct {
	Codes []string `json:"codes" binding:"required,min=1,max=64"`
}
