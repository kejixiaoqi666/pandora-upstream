package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	pinger, err := s.pinger(rec)
	if err != nil {
		return ProviderTestResult{}, err
	}
	res, _ := s.ping(ctx, rec.Adapter, pinger)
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

// pinger 构造渠道适配器并取它的连通测试接口；没有测试接口回 409。
func (s *Service) pinger(rec providerRecord) (provider.Pinger, error) {
	ad, err := s.adapter(rec)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	p, ok := ad.(provider.Pinger)
	if !ok {
		return nil, errs.Newf(errs.Conflict, "这个渠道没有可测试的接口")
	}
	return p, nil
}

// ping 在 providerTestBudget 内向渠道发一次只读请求，连不上时把原因写成给管理员看的一句话；另返回原始错误。
func (s *Service) ping(ctx context.Context, adapter string, p provider.Pinger) (ProviderTestResult, error) {
	pctx, cancel := context.WithTimeout(ctx, providerTestBudget)
	defer cancel()
	start := s.now()
	msg, perr := p.Ping(pctx)
	res := ProviderTestResult{OK: perr == nil, Latency: s.now().Sub(start), GatewayMessage: msg}
	if perr != nil {
		res.Reason = pingReason(adapter, perr)
		var he *provider.HTTPError
		if errors.As(perr, &he) && res.GatewayMessage == "" {
			res.GatewayMessage = he.Message
		}
	}
	return res, perr
}

// ProviderPing 是一个收新单的在线渠道的定时连通测试结果。
type ProviderPing struct {
	Code        string
	DisplayName string
	OK          bool
	// Reason 是没连通时的简短说明，只取固定的几类（scheduledReason），连通时为空串。
	Reason  string
	Latency time.Duration
	// Fails 是连同这一次在内连续没连通的次数（payment 记在库里，重启后接着数），连通时为 0；到 PingDownAfter 时选渠道里暂停这个渠道。
	Fails int
}

// PingAcceptingProviders 给系统状态的定时连通测试：并发测每个启用且收新单的在线渠道，只用已保存的配置，按渠道排序返回。
// 结果记进选渠道的权重（notePings）：连续 PingDownAfter 次没连通的渠道暂停，复测连通后恢复；ctx 被取消的一轮不记、回错误。
// 凭据不全、配置建不出适配器的渠道直接算没连通（用户下单也会失败）；线下渠道和没有测试接口的渠道跳过。
// 不记审计：手动测试记审计是因为管理员可能把没保存的密钥发去新地址；这里只把已保存的凭据发往已保存的地址，和查单巡检一样。
func (s *Service) PingAcceptingProviders(ctx context.Context) ([]ProviderPing, error) {
	rows, err := s.repo.ListAcceptingProviders(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderPing, 0, len(rows))
	pingers := map[int]func() (ProviderTestResult, error){}
	for _, m := range rows {
		if !slices.Contains(OnlineAdapters, m.Adapter) {
			continue
		}
		r := ProviderPing{Code: m.Code, DisplayName: m.DisplayName}
		rec, err := s.record(m)
		var ad provider.Provider
		switch {
		case err != nil:
			r.Reason = "渠道凭据解不开"
		case len(missingCredentials(m.Adapter, rec.BaseURL, normalized{baseURL: rec.BaseURL}, rec.Creds)) > 0:
			r.Reason = "渠道凭据不全"
		default:
			if ad, err = s.adapter(rec); err != nil {
				ad, r.Reason = nil, "渠道配置校验未通过"
			}
		}
		if ad != nil {
			p, ok := ad.(provider.Pinger)
			if !ok {
				continue // 没有测试接口：不测、不列
			}
			adapter := rec.Adapter
			pingers[len(out)] = func() (ProviderTestResult, error) { return s.ping(ctx, adapter, p) }
		}
		out = append(out, r)
	}
	var wg sync.WaitGroup
	for i, f := range pingers {
		wg.Go(func() {
			res, perr := f()
			out[i].OK, out[i].Latency = res.OK, res.Latency
			if perr != nil {
				out[i].Reason = scheduledReason(perr)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err // 停机时被取消的测试不算没连通
	}
	if err := s.notePings(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// scheduledReason 是定时测试没连通时的说明：只给固定的几类，不带底层错误原文。定时结果会进日志、系统状态和告警，
// 而底层错误里可能夹着渠道回显的请求地址（易支付的查询串里有商户密钥），手动测试那样回原文太冒险。
func scheduledReason(err error) string {
	var blocked *safehttp.BlockedError
	var he *provider.HTTPError
	switch {
	case errors.As(err, &blocked):
		return "渠道地址指向内网或保留地址，已拦下"
	case errors.Is(err, context.DeadlineExceeded):
		return "渠道在规定时间内没有应答"
	case errors.As(err, &he) && he.Status > 0:
		return fmt.Sprintf("渠道回了 HTTP %d", he.Status)
	}
	return "连不上渠道或渠道回应无法识别"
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
