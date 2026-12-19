package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/module/payment/provider"
	btcpay "github.com/aegispanel/aegis/internal/module/payment/provider/btcpay"
	coinbase "github.com/aegispanel/aegis/internal/module/payment/provider/coinbase"
	coinpayments "github.com/aegispanel/aegis/internal/module/payment/provider/coinpayments"
	"github.com/aegispanel/aegis/internal/module/payment/provider/epay"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// credentials 是渠道凭据明文（封存前 JSON 编码）。
// *ChangedAt / *ChangedBy 记密钥与 Webhook 密钥最近一次由谁、何时改的（后台显示用），和密钥一起封存；
// 这几项加上之前写入的凭据没有它们，读出为 nil。
type credentials struct {
	MerchantID             string     `json:"merchant_id,omitempty"`
	Key                    string     `json:"key,omitempty"`
	WebhookSecret          string     `json:"webhook_secret,omitempty"`
	KeyChangedAt           *time.Time `json:"key_changed_at,omitempty"`
	KeyChangedBy           *uuid.UUID `json:"key_changed_by,omitempty"`
	WebhookSecretChangedAt *time.Time `json:"webhook_secret_changed_at,omitempty"`
	WebhookSecretChangedBy *uuid.UUID `json:"webhook_secret_changed_by,omitempty"`
}

// providerRecord 是读出并解封后的一条渠道。
type providerRecord struct {
	ID                                    uuid.UUID
	Code, Adapter, DisplayName            string
	Enabled, AcceptingNew, HasCredentials bool
	BaseURL, SubmitPath, APIPath          string
	Methods                               []string
	DefaultMethod                         string
	AllowPrivateHost                      bool
	MinAmount                             decimal.Decimal
	FeeFixed, FeePercent                  decimal.Decimal
	NotifyDomain                          string
	NotifyURLs                            []string // 验签可接受的回调地址，adapterFor 填
	Creds                                 credentials
}

func credentialsAAD(id uuid.UUID) []byte {
	return []byte("payment_provider:" + id.String())
}

func (s *Service) sealCredentials(id uuid.UUID, c credentials) ([]byte, error) {
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return s.sealer.Seal(plain, credentialsAAD(id))
}

func (s *Service) openCredentials(id uuid.UUID, sealed []byte) (credentials, error) {
	if len(sealed) == 0 {
		return credentials{}, nil
	}
	plain, err := s.sealer.Open(sealed, credentialsAAD(id))
	if err != nil {
		return credentials{}, errors.New("渠道凭据无法解密")
	}
	var c credentials
	if err := json.Unmarshal(plain, &c); err != nil {
		return credentials{}, errors.New("渠道凭据格式无效")
	}
	return c, nil
}

func (s *Service) record(m model.Provider) (providerRecord, error) {
	creds, err := s.openCredentials(m.ID, m.CredentialsSealed)
	if err != nil {
		return providerRecord{}, err
	}
	return providerRecord{
		ID:               m.ID,
		Code:             m.Code,
		Adapter:          m.Adapter,
		DisplayName:      m.DisplayName,
		Enabled:          m.Enabled,
		AcceptingNew:     m.AcceptingNew,
		HasCredentials:   len(m.CredentialsSealed) > 0,
		BaseURL:          m.BaseURL,
		SubmitPath:       m.SubmitPath,
		APIPath:          m.APIPath,
		Methods:          m.Methods,
		DefaultMethod:    m.DefaultMethod,
		AllowPrivateHost: m.AllowPrivateHost,
		MinAmount:        m.MinAmount,
		FeeFixed:         m.FeeFixed,
		FeePercent:       m.FeePercent,
		NotifyDomain:     m.NotifyDomain,
		Creds:            creds,
	}, nil
}

func (s *Service) loadProvider(ctx context.Context, code string) (providerRecord, error) {
	m, ok, err := s.repo.ProviderByCode(ctx, code)
	if err != nil {
		return providerRecord{}, err
	}
	if !ok {
		return providerRecord{}, ErrProviderNotFound
	}
	return s.record(m)
}

func (s *Service) buildAdapter(p providerRecord) (provider.Provider, error) {
	switch p.Adapter {
	case AdapterEpay:
		return epay.New(epay.Config{
			BaseURL:          p.BaseURL,
			MerchantID:       p.Creds.MerchantID,
			Key:              p.Creds.Key,
			SubmitPath:       p.SubmitPath,
			APIPath:          p.APIPath,
			DefaultMethod:    p.DefaultMethod,
			AllowPrivateHost: s.cfg.AllowPrivateHosts && p.AllowPrivateHost,
		})
	case AdapterBTCPay:
		return btcpay.New(btcpay.Config{
			BaseURL:          p.BaseURL,
			StoreID:          p.Creds.MerchantID,
			APIKey:           p.Creds.Key,
			WebhookSecret:    p.Creds.WebhookSecret,
			AllowPrivateHost: s.cfg.AllowPrivateHosts && p.AllowPrivateHost,
		})
	case AdapterCoinbase:
		return coinbase.New(coinbase.Config{
			BaseURL:          p.BaseURL,
			APIKey:           p.Creds.Key,
			WebhookSecret:    p.Creds.WebhookSecret,
			AllowPrivateHost: s.cfg.AllowPrivateHosts && p.AllowPrivateHost,
		})
	case AdapterCoinPayments:
		return coinpayments.New(coinpayments.Config{
			BaseURL:          p.BaseURL,
			ClientID:         p.Creds.MerchantID,
			ClientSecret:     p.Creds.Key,
			NotifyURLs:       p.NotifyURLs,
			AllowPrivateHost: s.cfg.AllowPrivateHosts && p.AllowPrivateHost,
		})
	default:
		return nil, ErrProviderNotFound
	}
}

func (s *Service) adapterFor(ctx context.Context, code string, forNew bool) (providerRecord, provider.Provider, error) {
	p, err := s.loadProvider(ctx, code)
	if err != nil {
		return providerRecord{}, nil, err
	}
	if !p.Enabled {
		return providerRecord{}, nil, ErrProviderDisabled
	}
	if forNew && !p.AcceptingNew {
		return providerRecord{}, nil, ErrProviderPaused
	}
	// 只有 CoinPayments 的回调签名里带回调地址；别的渠道不多读一次设置
	if p.Adapter == AdapterCoinPayments {
		if p.NotifyURLs, err = s.notifyURLCandidates(ctx, p.Code, p.NotifyDomain); err != nil {
			return providerRecord{}, nil, err
		}
	}
	ad, err := s.adapter(p)
	if errors.Is(err, ErrProviderNotFound) {
		// 线下渠道没有适配器：对回调与查单就是「没有这个渠道」
		return providerRecord{}, nil, err
	}
	if err != nil {
		return providerRecord{}, nil, errs.Wrap(errs.Internal, err)
	}
	return p, ad, nil
}

// providerMethods 是一个渠道此刻能选的支付方式。onChain 为假（发布开关 release.billing.onchain 关着）时去掉链上 USDT 方式。
func providerMethods(p providerRecord, onChain bool) []string {
	var out []string
	if len(p.Methods) > 0 {
		out = append(out, p.Methods...)
	} else if p.DefaultMethod != "" {
		out = []string{p.DefaultMethod}
	}
	return slices.DeleteFunc(out, func(m string) bool {
		return !ValidEpayMethod(m) || (!onChain && epay.OnChainMethod(m))
	})
}

// onChainReleased 读链上 USDT 方式对付款人的发布开关（迁移 00210 按当时是否已在用来种，没用过的种成关，要卖时在管理后台打开；
// 全站关着时后台名单里的账号照样能选）。
func (s *Service) onChainReleased(ctx context.Context, userID uuid.UUID) (bool, error) {
	return s.settings.SwitchEnabledFor(ctx, settingssvc.SwitchReleaseOnchain, userID)
}

func resolveMethod(p providerRecord, requested string, onChain bool) (string, error) {
	allowed := providerMethods(p, onChain)
	requested = strings.TrimSpace(requested)
	if requested == "" {
		if len(allowed) == 0 {
			if p.Adapter == AdapterEpay {
				return "", errs.Invalid(map[string]string{"method": "该渠道没有可用的支付方式"})
			}
			return "", nil
		}
		if slices.Contains(allowed, p.DefaultMethod) {
			return p.DefaultMethod, nil
		}
		return allowed[0], nil
	}
	if !slices.Contains(allowed, requested) {
		return "", errs.Invalid(map[string]string{"method": "该渠道不支持所选支付方式"})
	}
	return requested, nil
}

// PaymentMethods 列出用户端可选的支付方式。
// amount 是这张单的应付（可为 nil）；给了且为正时每种方式带上这次的手续费与合计。
func (s *Service) PaymentMethods(ctx context.Context, amount *decimal.Decimal) ([]PaymentMethod, error) {
	rows, err := s.repo.ListAcceptingProviders(ctx)
	if err != nil {
		return nil, err
	}
	// 用户端登录后才能列（路由挂 RequireAuth）；拿不到登录用户时只看全站值
	var userID uuid.UUID
	if p, ok := authn.From(ctx); ok {
		userID = p.UserID
	}
	onChain, err := s.onChainReleased(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := []PaymentMethod{}
	for _, m := range rows {
		if m.Adapter == AdapterOffline {
			continue
		}
		// 列方式用不到凭据，不解封
		methods := providerMethods(providerRecord{Adapter: m.Adapter, Methods: m.Methods, DefaultMethod: m.DefaultMethod}, onChain)
		if len(methods) == 0 {
			if m.Adapter == AdapterEpay {
				continue
			}
			methods = []string{""}
		}
		for _, method := range methods {
			pm := PaymentMethod{
				Provider:    m.Code,
				DisplayName: m.DisplayName,
				Method:      method,
				FeeFixed:    m.FeeFixed,
				FeePercent:  m.FeePercent,
				MinAmount:   m.MinAmount,
			}
			switch method {
			case "alipay", "wxpay", "wechat":
				pm.routingRole = m.RoutingRole
			}
			if amount != nil && amount.IsPositive() {
				fee := Surcharge(*amount, m.FeeFixed, m.FeePercent)
				total := amount.Add(fee)
				pm.Fee = &fee
				pm.Total = &total
			}
			out = append(out, pm)
		}
	}
	return s.routeMethods(ctx, out, amount), nil
}

// MinPayment 返回在线支付最低额（元）；没有启用且收新单的在线渠道时为 0。
func (s *Service) MinPayment(ctx context.Context) (decimal.Decimal, error) {
	amt, ok, err := s.repo.MinAcceptingAmount(ctx)
	if err != nil {
		return decimal.Zero, err
	}
	if !ok {
		return decimal.Zero, nil
	}
	return amt, nil
}
