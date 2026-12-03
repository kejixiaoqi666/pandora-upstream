package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

// providerTestBudget 是一次测试连通的总时长（单个请求另受 safehttp.Timeout 约束）。
const providerTestBudget = 10 * time.Second

// ProviderTestResult 是测试连通的结果。连不上不算接口错误，OK 为 false、Reason 写我方判断的原因。
type ProviderTestResult struct {
	OK bool
	// Latency 是向渠道发请求到收到应答（或失败）的耗时。
	Latency time.Duration
	// GatewayMessage 是渠道响应里的原话（截断到 200 字），没有为空串。
	GatewayMessage string
	// Reason 是没连通时我方的简短说明（不带地址与密钥），连通时为空串。
	Reason string
}

// TestProvider 用渠道当前的配置、或请求里还没保存的值，向渠道发一个只读请求看连不连得通。
// in 为 nil 时只用已保存的值；给了就和 UpdateProvider 同一套校验与合并：密钥类留空 = 用已保存的，
// 改了站点地址又没给新密钥回 422（不把已保存的密钥发到新地址）。不写库，只记一条审计（不带密钥与原话）。
func (s *Service) TestProvider(ctx context.Context, code string, in *ProviderSettings) (ProviderTestResult, error) {
	code = strings.TrimSpace(code)
	m, ok, err := s.repo.ProviderByCode(ctx, code)
	if err != nil {
		return ProviderTestResult{}, err
	}
	if !ok {
		return ProviderTestResult{}, errs.New(errs.NotFound)
	}
	if !slices.Contains(OnlineAdapters, m.Adapter) {
		return ProviderTestResult{}, errs.Newf(errs.Conflict, "这个渠道没有可测试的接口")
	}
	rec, err := s.record(m)
	if err != nil {
		return ProviderTestResult{}, errs.Wrap(errs.Internal, err)
	}
	if in != nil {
		norm, fields := normalizeSettings(*in, m.Adapter, s.cfg.AllowPrivateHosts)
		if len(fields) > 0 {
			return ProviderTestResult{}, errs.Invalid(fields)
		}
		creds := rec.Creds
		if norm.merchantID != "" {
			creds.MerchantID = norm.merchantID
		}
		if norm.key != "" {
			creds.Key = norm.key
		}
		if norm.webhookSecret != "" {
			creds.WebhookSecret = norm.webhookSecret
		}
		if missing := missingCredentials(m.Adapter, rec.BaseURL, norm, creds); len(missing) > 0 {
			return ProviderTestResult{}, errs.Invalid(missing)
		}
		next := recordFromNormalized(m.Code, m.Adapter, norm, creds, rec.Enabled, rec.AcceptingNew, rec.MinAmount, rec.FeeFixed, rec.FeePercent)
		next.ID = rec.ID
		rec = next
	}
	if in == nil {
		if missing := missingCredentials(m.Adapter, rec.BaseURL, normalized{baseURL: rec.BaseURL}, rec.Creds); len(missing) > 0 {
			return ProviderTestResult{}, errs.Invalid(missing)
		}
	}
	if err := trialBuildAdapter(s, rec); err != nil {
		return ProviderTestResult{}, err
	}
	ad, err := s.adapter(rec)
	if err != nil {
		return ProviderTestResult{}, errs.Wrap(errs.Internal, err)
	}
	pinger, ok := ad.(provider.Pinger)
	if !ok {
		return ProviderTestResult{}, errs.Newf(errs.Conflict, "这个渠道没有可测试的接口")
	}

	pctx, cancel := context.WithTimeout(ctx, providerTestBudget)
	start := s.now()
	msg, perr := pinger.Ping(pctx)
	cancel()
	res := ProviderTestResult{OK: perr == nil, Latency: s.now().Sub(start), GatewayMessage: msg}
	if perr != nil {
		res.Reason = pingReason(rec.Adapter, perr)
		var he *provider.HTTPError
		if errors.As(perr, &he) && res.GatewayMessage == "" {
			res.GatewayMessage = he.Message
		}
	}
	// 测试会把密钥发给渠道：记一条审计，只记结果、是否用了未保存的值
	if err := s.tx.Do(ctx, func(ctx context.Context) error {
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "payment_provider.test",
			ResourceType: "payment_provider",
			ResourceID:   &m.ID,
			Data: map[string]any{
				"ok": res.OK, "latency_ms": res.Latency.Milliseconds(), "unsaved": in != nil, "reason": res.Reason,
			},
		})
	}); err != nil {
		return ProviderTestResult{}, err
	}
	return res, nil
}

// pingReason 把测试失败的错误转成给管理员看的一句话：去掉适配器前缀，拨号被拦、超时单独说。
func pingReason(adapter string, err error) string {
	var blocked *safehttp.BlockedError
	switch {
	case errors.As(err, &blocked):
		return "渠道地址指向内网或保留地址，已拦下"
	case errors.Is(err, context.DeadlineExceeded):
		return "渠道在规定时间内没有应答"
	}
	return strings.TrimPrefix(err.Error(), adapter+": ")
}

// missingCredentials 是保存与测试共用的凭据齐全检查（creds 是合并了表单新值之后的凭据）。
// 改了站点地址必须重填密钥（同 settings 改 SMTP 服务器须重填口令）：查单时密钥以明文出现在发往该地址的 URL 里，
// 不能让只改地址的人把现有密钥带去别的站点。
func missingCredentials(adapter, savedBaseURL string, norm normalized, creds credentials) map[string]string {
	missing := map[string]string{}
	if norm.baseURL != savedBaseURL && norm.key == "" {
		missing["key"] = "改了站点地址，需要重新填写密钥"
	}
	if creds.MerchantID == "" && adapter != AdapterCoinbase {
		missing["merchant_id"] = "该渠道还没有商户号，需填写"
	}
	if creds.Key == "" {
		missing["key"] = "该渠道还没有密钥，需填写"
	}
	if (adapter == AdapterBTCPay || adapter == AdapterCoinbase) && creds.WebhookSecret == "" {
		missing["webhook_secret"] = "该渠道还没有 Webhook 密钥，需填写"
	}
	return missing
}
