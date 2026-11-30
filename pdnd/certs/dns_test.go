package certs

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"

	"github.com/aegispanel/nodeagent/core"
)

// fakeDNSHost 是测试用的 DNS 托管商：Present 把 TXT 记录写进进程内的假 DNS，CleanUp 删掉。
// 凭据按真实托管商的方式从进程环境读（FAKEHOST_TOKEN），用来验证凭据确实是在申请期间注入、结束后撤走的。
type fakeDNSHost struct {
	zone      *fakeDNS
	mu        sync.Mutex
	presented []string
	cleaned   []string
	seenToken string
	failWith  error
}

func (h *fakeDNSHost) Present(ctx context.Context, domain, token, keyAuth string) error {
	h.mu.Lock()
	h.seenToken = os.Getenv("FAKEHOST_TOKEN")
	h.mu.Unlock()
	if h.failWith != nil {
		return h.failWith
	}
	info := dns01.GetChallengeInfo(ctx, domain, keyAuth)
	h.zone.addTXT(info.EffectiveFQDN, info.Value)
	h.mu.Lock()
	h.presented = append(h.presented, domain)
	h.mu.Unlock()
	return nil
}

func (h *fakeDNSHost) CleanUp(ctx context.Context, domain, token, keyAuth string) error {
	info := dns01.GetChallengeInfo(ctx, domain, keyAuth)
	h.zone.removeTXT(info.EffectiveFQDN, info.Value)
	h.mu.Lock()
	h.cleaned = append(h.cleaned, domain)
	h.mu.Unlock()
	return nil
}

// fakeConstructorError 是假托管商缺凭据时的报错原文，用来验证它不会进错误详情。
const fakeConstructorError = "RAW-CONSTRUCTOR-TEXT FAKEHOST_TOKEN 没设置"

// registerFakeDNSHost 临时登记名为 faketest 的托管商（凭据变量 FAKEHOST_TOKEN），测试结束撤销。
func registerFakeDNSHost(t *testing.T, h *fakeDNSHost) {
	t.Helper()
	dnsProviders["faketest"] = func() (challenge.Provider, error) {
		if os.Getenv("FAKEHOST_TOKEN") == "" {
			return nil, errors.New(fakeConstructorError)
		}
		return h, nil
	}
	dnsCredentials["faketest"] = [][]string{{"FAKEHOST_TOKEN"}}
	t.Cleanup(func() {
		delete(dnsProviders, "faketest")
		delete(dnsCredentials, "faketest")
	})
}

// dnsTestManager 起一个走 DNS-01 的测试管理器：假 DNS 既是 pebble 的权威解析，也是 lego 查传播用的解析器（跳过传播检查，
// 因为这个假 DNS 不是任何真实域名的权威服务器，TXT 写进去 pebble 立刻能查到）。
func dnsTestManager(t *testing.T) (*Manager, *testCA, *fakeDNS, *fakeClock) {
	t.Helper()
	useIdentityJitter(t)
	zone := startFakeDNS(t)
	ca := startTestCA(t, true, zone.addr())
	clock := newFakeClock()
	m := newTestManager(t, ca, t.TempDir(), clock)
	m.opts.DNSChallengeOptions = []dns01.ChallengeOption{dns01.DisableAuthoritativeNssPropagationRequirement(), dns01.DisableRecursiveNSsPropagationRequirement()}
	return m, ca, zone, clock
}

func dnsWant(id, provider, token string) core.CertWant {
	return core.CertWant{Identifier: id, DNS: &core.DNSChallenge{Provider: provider, Env: map[string]string{"FAKEHOST_TOKEN": token}}}
}

// DNS-01：不监听 80 端口、域名不必解析到本机，TXT 记录由托管商写入；申请完凭据从进程环境里撤走，TXT 记录被清掉。
func TestManagerIssuesViaDNS01(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	host := &fakeDNSHost{zone: zone}
	registerFakeDNSHost(t, host)
	// 故意不 setA：HTTP-01 在这里不可能成功，只有 DNS-01 能过
	m.Want([]core.CertWant{dnsWant("dns.example.com", "faketest", "tok-secret-1234")})
	m.step(context.Background())

	leaf := leafFromManager(t, m, "dns.example.com")
	if !slices.Contains(leaf.DNSNames, "dns.example.com") {
		t.Fatalf("DNSNames = %v", leaf.DNSNames)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if !slices.Equal(host.presented, []string{"dns.example.com"}) || !slices.Equal(host.cleaned, []string{"dns.example.com"}) {
		t.Fatalf("写入 %v 清理 %v", host.presented, host.cleaned)
	}
	if host.seenToken != "tok-secret-1234" {
		t.Fatalf("托管商没读到注入的凭据: %q", host.seenToken)
	}
	if v, ok := os.LookupEnv("FAKEHOST_TOKEN"); ok {
		t.Fatalf("申请结束后凭据还留在进程环境里: %q", v)
	}
	zone.mu.Lock()
	defer zone.mu.Unlock()
	for name, values := range zone.txt {
		if len(values) != 0 {
			t.Fatalf("TXT 记录没清干净: %s %v", name, values)
		}
	}
}

// 原来的环境变量在申请后要还原成申请前的值，不能被凭据顶掉。
func TestDNSEnvRestoresPreviousValue(t *testing.T) {
	registerFakeDNSHost(t, &fakeDNSHost{})
	t.Setenv("FAKEHOST_TOKEN", "before-value")
	err := withDNSEnv("faketest", map[string]string{"FAKEHOST_TOKEN": "during-value"}, func() error {
		if got := os.Getenv("FAKEHOST_TOKEN"); got != "during-value" {
			t.Fatalf("申请期间 = %q", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("FAKEHOST_TOKEN"); got != "before-value" {
		t.Fatalf("申请后 = %q，应还原", got)
	}
}

// 只收所选托管商自己的凭据变量：进程级变量、别家托管商的凭据、<凭据>_FILE、改 lego 行为的变量一律拒绝，
// 而且一个都不设。
func TestDNSEnvRejectsEverythingButProviderCredentials(t *testing.T) {
	registerFakeDNSHost(t, &fakeDNSHost{})
	for _, key := range []string{
		"PATH", "LD_PRELOAD", "HTTPS_PROXY", "SSL_CERT_FILE", "GOTRACEBACK", "HOSTALIASES", "NOTIFY_SOCKET",
		"FAKEHOST_TOKEN_FILE", "CLOUDFLARE_DNS_API_TOKEN", "CLOUDFLARE_BASE_URL", "DO_API_URL",
		"LEGO_CA_CERTIFICATES", "LEGO_DISABLE_CNAME_SUPPORT", "lowercase", "A B", "1ABC", "",
	} {
		called := false
		err := withDNSEnv("faketest", map[string]string{"FAKEHOST_TOKEN": "x", key: "y"}, func() error { called = true; return nil })
		if err == nil || called {
			t.Errorf("变量名 %q 应被拒绝 err=%v called=%v", key, err, called)
		}
		if _, ok := os.LookupEnv("FAKEHOST_TOKEN"); ok {
			t.Errorf("变量名 %q 被拒绝时不该设置任何变量", key)
		}
	}
}

// 托管商建不出来时，错误详情不带托管商库的报错原文（它会回显读到的值），只说要哪几套凭据。
func TestDNSProviderConstructorErrorTextStaysOutOfDetail(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	registerFakeDNSHost(t, &fakeDNSHost{zone: zone})
	const id = "raw.example.com"
	m.Want([]core.CertWant{{Identifier: id, DNS: &core.DNSChallenge{Provider: "faketest", Env: map[string]string{}}}})
	m.step(context.Background())
	st := m.Status(id)
	if st.ErrorCode != ReasonDNSConfigInvalid {
		t.Fatalf("原因码 %q 详情 %q", st.ErrorCode, st.ErrorDetail)
	}
	if strings.Contains(st.ErrorDetail, "RAW-CONSTRUCTOR-TEXT") {
		t.Fatalf("错误详情带着托管商库的报错原文：%q", st.ErrorDetail)
	}
	if !strings.Contains(st.ErrorDetail, "FAKEHOST_TOKEN") {
		t.Fatalf("错误详情应说明要哪些凭据变量：%q", st.ErrorDetail)
	}
}

// 托管商名字不认识、缺凭据：原因码是 dns_config_invalid，不是"未知"。
func TestDNSConfigInvalid(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	registerFakeDNSHost(t, &fakeDNSHost{zone: zone})
	cases := map[string]core.CertWant{
		"托管商不认识": dnsWant("a.example.com", "no-such-host", "tok-secret-1234"),
		"缺凭据":    {Identifier: "b.example.com", DNS: &core.DNSChallenge{Provider: "faketest", Env: map[string]string{}}},
		"变量名不合规": {Identifier: "c.example.com", DNS: &core.DNSChallenge{Provider: "faketest", Env: map[string]string{"LD_PRELOAD": "/x.so"}}},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			m.Want([]core.CertWant{want})
			m.step(context.Background())
			st := m.Status(want.Identifier)
			if st.ErrorCode != ReasonDNSConfigInvalid {
				t.Fatalf("原因码 %q 详情 %q", st.ErrorCode, st.ErrorDetail)
			}
			if _, ok := m.Certificate(want.Identifier); ok {
				t.Fatal("配置无效不该出证书")
			}
		})
	}
}

// DNS-01 不能给 IP 申请。
func TestDNSRejectsIPIdentifier(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	registerFakeDNSHost(t, &fakeDNSHost{zone: zone})
	m.Want([]core.CertWant{dnsWant("127.0.0.1", "faketest", "tok-secret-1234")})
	m.step(context.Background())
	if st := m.Status("127.0.0.1"); st.ErrorCode != ReasonDNSConfigInvalid {
		t.Fatalf("原因码 %q 详情 %q", st.ErrorCode, st.ErrorDetail)
	}
}

// 托管商接口报错：原因码 dns_provider_failed；错误里回显的凭据值要被抹成 ***。
func TestDNSProviderFailureScrubsSecret(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	registerFakeDNSHost(t, &fakeDNSHost{zone: zone, failWith: errors.New("401 unauthorized: bad token tok-secret-1234 for zone")})
	m.Want([]core.CertWant{dnsWant("fail.example.com", "faketest", "tok-secret-1234")})
	m.step(context.Background())
	st := m.Status("fail.example.com")
	if st.ErrorCode != ReasonDNSProviderFailed {
		t.Fatalf("原因码 %q 详情 %q", st.ErrorCode, st.ErrorDetail)
	}
	if strings.Contains(st.ErrorDetail, "tok-secret-1234") || !strings.Contains(st.ErrorDetail, "***") {
		t.Fatalf("详情里的凭据没抹掉: %q", st.ErrorDetail)
	}
}

// lego 等 TXT 记录可见超时（错误带 "dns01: " 前缀）归 dns_provider_failed；CA 自己报的问题仍按 CA 的分类走。
func TestDNSIssueErrorClassification(t *testing.T) {
	timeout := errors.New("error: one or more domains had a problem:\n[a.example.com] dns01: time limit exceeded: last error: NS ns1 did not return the expected TXT record")
	if code, _, _ := classify(dnsIssueError(timeout)); code != ReasonDNSProviderFailed {
		t.Fatalf("propagation timeout classified as %q", code)
	}
	presenting := errors.New("[a.example.com] error presenting token: cloudflare: failed to find zone")
	if code, _, _ := classify(dnsIssueError(presenting)); code != ReasonDNSProviderFailed {
		t.Fatalf("present failure classified as %q", code)
	}
	if code, _, _ := classify(dnsIssueError(errors.New("something else"))); code != ReasonUnknown {
		t.Fatalf("unrelated error classified as %q", code)
	}
	ca := &acme.ProblemDetails{Type: "urn:ietf:params:acme:error:unauthorized", Detail: "dns01: incorrect TXT record"}
	if code, _, _ := classify(dnsIssueError(ca)); code != ReasonValidationFailed {
		t.Fatalf("CA validation problem classified as %q", code)
	}
}

// 管理员改了 DNS 配置（修正凭据）后，不等上一轮的失败退避，立刻重试。
func TestDNSConfigChangeClearsBackoff(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	host := &fakeDNSHost{zone: zone, failWith: errors.New("denied")}
	registerFakeDNSHost(t, host)
	m.Want([]core.CertWant{dnsWant("retry.example.com", "faketest", "wrong-token-1")})
	m.step(context.Background())
	st := m.Status("retry.example.com")
	if st.ErrorCode == "" || st.NextAttempt.IsZero() {
		t.Fatalf("第一次应失败并进入退避: %+v", st)
	}
	// 同样的配置再 Want 一次：退避不能被清掉
	m.Want([]core.CertWant{dnsWant("retry.example.com", "faketest", "wrong-token-1")})
	if got := m.Status("retry.example.com"); !got.NextAttempt.Equal(st.NextAttempt) {
		t.Fatalf("配置没变，退避不该被动: %v -> %v", st.NextAttempt, got.NextAttempt)
	}
	// 改了凭据 + 托管商恢复：立刻成功，不用等
	host.mu.Lock()
	host.failWith = nil
	host.mu.Unlock()
	m.Want([]core.CertWant{dnsWant("retry.example.com", "faketest", "right-token-2")})
	m.step(context.Background())
	if _, ok := m.Certificate("retry.example.com"); !ok {
		t.Fatalf("改配置后应立刻重试成功: %+v", m.Status("retry.example.com"))
	}
}

// HTTP-01 与 DNS-01 的证书可以在同一个管理器里并存，互不影响。
func TestHTTPAndDNSCoexist(t *testing.T) {
	m, _, zone, _ := dnsTestManager(t)
	registerFakeDNSHost(t, &fakeDNSHost{zone: zone})
	zone.setA("web.example.com", "127.0.0.1")
	m.Want([]core.CertWant{
		{Identifier: "web.example.com"},
		dnsWant("wild.example.com", "faketest", "tok-secret-1234"),
	})
	for i := 0; i < 4; i++ {
		m.step(context.Background())
	}
	for _, id := range []string{"web.example.com", "wild.example.com"} {
		if _, ok := m.Certificate(id); !ok {
			t.Fatalf("%s 没出证书: %+v", id, m.Status(id))
		}
	}
}
