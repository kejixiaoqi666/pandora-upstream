package certs

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/acme/api"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/lego"
	"github.com/go-acme/lego/v5/registration"

	"github.com/aegispanel/nodeagent/core"
)

// acmeUser 实现 registration.User：不填邮箱（LE 已不发到期邮件，提醒由面板做）。
type acmeUser struct {
	key crypto.Signer
	reg *acme.ExtendedAccount
}

func (u *acmeUser) GetEmail() string                       { return "" }
func (u *acmeUser) GetRegistration() *acme.ExtendedAccount { return u.reg }
func (u *acmeUser) GetPrivateKey() crypto.Signer           { return u.key }

type issuer struct {
	client   *lego.Client
	httpPort int
	dnsOpts  []dns01.ChallengeOption
}

func newIssuer(ctx context.Context, st *store, opts Options, force bool) (*issuer, error) {
	dirURL := opts.DirectoryURL
	if dirURL == "" {
		dirURL = lego.DirectoryURLLetsEncrypt
	}
	httpPort := opts.HTTPPort
	if httpPort == 0 {
		httpPort = 80
	}

	var user *acmeUser

	if !force {
		acc, err := st.loadAccount()
		if err != nil {
			return nil, &issueError{code: ReasonStoreFailed, err: err}
		}
		if acc != nil && acc.DirectoryURL == dirURL && acc.KeyPEM != "" && acc.URI != "" {
			key, err := parseAccountPrivateKey(acc.KeyPEM)
			if err != nil {
				return nil, &issueError{code: ReasonStoreFailed, err: err}
			}
			user = &acmeUser{
				key: key,
				reg: &acme.ExtendedAccount{Location: acc.URI},
			}
		}
	}

	if user == nil {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, &issueError{code: ReasonAccountFailed, err: err}
		}
		user = &acmeUser{key: key}

		client, err := buildLegoClient(dirURL, user, opts)
		if err != nil {
			return nil, wrapAccountErr(err)
		}

		reg, err := client.Registration.Register(ctx, registration.RegisterOptions{TermsOfServiceAgreed: true})
		if err != nil {
			return nil, wrapAccountErr(err)
		}
		user.reg = reg

		keyPEM, err := marshalECPrivateKeyPEM(key)
		if err != nil {
			return nil, &issueError{code: ReasonStoreFailed, err: err}
		}
		if err := st.saveAccount(&accountFile{
			DirectoryURL: dirURL,
			URI:          reg.Location,
			KeyPEM:       keyPEM,
		}); err != nil {
			return nil, &issueError{code: ReasonStoreFailed, err: err}
		}

		return &issuer{client: client, httpPort: httpPort, dnsOpts: opts.DNSChallengeOptions}, nil
	}

	client, err := buildLegoClient(dirURL, user, opts)
	if err != nil {
		return nil, wrapAccountErr(err)
	}
	return &issuer{client: client, httpPort: httpPort, dnsOpts: opts.DNSChallengeOptions}, nil
}

func buildLegoClient(dirURL string, user *acmeUser, opts Options) (*lego.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    opts.RootCAs,
		MinVersion: tls.VersionTLS12,
	}
	httpClient := &http.Client{
		Timeout:   30 * time.Second,
		Transport: failFast{next: tr},
	}
	// 从 NewConfig 起步：它带着证书下载的超时与请求限速缺省值，结构体字面量会把它们留成 0
	cfg := lego.NewConfig(user)
	cfg.CADirURL = dirURL
	cfg.UserAgent = "pandora-native"
	cfg.HTTPClient = httpClient
	return lego.NewClient(cfg)
}

// failFast 让 CA 对 POST 回的 429 与 5xx（501 除外）在这一次请求上就以错误结束，退避统一归 Manager 管。
// lego 5.10.1 起 retrievablePost 对这些状态按 Retry-After 睡着重试（最多 20 次），只有 ctx 结束才停：
// Let's Encrypt 限频给的 Retry-After 常是几小时，签发会睡满 doIssue 的 10 分钟超时，错误从 rate_limited 变成
// acme_unreachable、丢了 Retry-After；注册账户用的是 Run 的长 ctx，503 能把整个 Run 卡上十几个小时。
// 这里照 lego 解析问题文档的做法造 *acme.RateLimitedError（类型不是 rateLimited 的给 *acme.ProblemDetails），
// 以传输层错误返回：lego 对传输层错误不重试，classify 经 Unwrap 照样认得出。
type failFast struct{ next http.RoundTripper }

func (f failFast) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := f.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || !legoRetries(resp.StatusCode) {
		return resp, err
	}
	defer func() { _ = resp.Body.Close() }()

	prob := &acme.ProblemDetails{
		Method:     req.Method,
		URL:        req.URL.String(),
		HTTPStatus: resp.StatusCode,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(body, prob) != nil {
		prob.Detail = string(body)
	}
	if prob.Type == acme.RateLimitedErrorType {
		return nil, &acme.RateLimitedError{ProblemDetails: prob, RetryAfter: prob.RetryAfter}
	}
	return nil, prob
}

// legoRetries 是 lego 5.10.3 acme/api 的 isRetryable 会重试的状态（404 只在实验开关下重试，不算）。
func legoRetries(status int) bool {
	return status == http.StatusTooManyRequests ||
		(status >= http.StatusInternalServerError && status != http.StatusNotImplemented)
}

// parseRetryAfter 读 Retry-After：秒数或 HTTP 日期，读不出或已过去的算 0。
func parseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		if s <= 0 {
			return 0
		}
		return time.Duration(min(s, int64(math.MaxInt64/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

func wrapAccountErr(err error) error {
	if err == nil {
		return nil
	}
	code, _, _ := classify(err)
	if code == ReasonACMEUnreachable {
		return err
	}
	return &issueError{code: ReasonAccountFailed, err: err}
}

func parseAccountPrivateKey(pemStr string) (crypto.Signer, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("账户私钥 PEM 无效")
	}
	if block.Type != "EC PRIVATE KEY" {
		return nil, fmt.Errorf("账户私钥类型应为 EC PRIVATE KEY，实际为 %q", block.Type)
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return key, nil
}

func marshalECPrivateKeyPEM(key *ecdsa.PrivateKey) (string, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), nil
}

// http01Mu 串行化整个进程里的 HTTP-01 验证。一个节点进程接多个面板时每个面板各有一套证书管理，
// 它们各自在单个 goroutine 里一件件办，但彼此之间会争同一个本机验证端口（缺省 80）：后到的撞上
// 「端口被占用」会按失败退避，最长要等几小时才重试。DNS-01 不占端口，不在这里排队。
var http01Mu sync.Mutex

// lockHTTP01Challenge 取得 HTTP-01 验证的进程级互斥，返回解锁函数。
func lockHTTP01Challenge() func() {
	http01Mu.Lock()
	return http01Mu.Unlock
}

func checkChallengePort(port int) error {
	p := strconv.Itoa(port)
	ln, err := net.Listen("tcp", net.JoinHostPort("", p))
	if err != nil {
		return &issueError{code: ReasonChallengePortBusy, err: err}
	}
	_ = ln.Close()
	// macOS/BSD 上监听 "::port" (tcp6) 不会与 "127.0.0.1:port" (tcp4) 互斥；再试探 IPv4 以免漏检占口。
	if port > 0 {
		ln4, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", p))
		if err != nil {
			return &issueError{code: ReasonChallengePortBusy, err: err}
		}
		_ = ln4.Close()
	}
	return nil
}

// obtain 办一张证书：dns 为 nil 走 HTTP-01（本机 80 端口），否则走 DNS-01（经托管商 API 写 TXT 记录）。
// 同一个 lego 客户端在两种验证之间切换，所以每次都先清掉旧的验证器再装这次要用的（申请在 Manager 的单个 goroutine 里一件件办）。
func (is *issuer) obtain(ctx context.Context, id string, previous *x509.Certificate, dns *core.DNSChallenge) (certPEM, keyPEM []byte, err error) {
	if dns == nil {
		defer lockHTTP01Challenge()()
		if err := checkChallengePort(is.httpPort); err != nil {
			return nil, nil, err
		}
		is.client.Challenge.ResetSolvers()
		if err := is.client.Challenge.SetHTTP01Provider(http01.NewProviderServer("", strconv.Itoa(is.httpPort))); err != nil {
			return nil, nil, err
		}
		return is.order(ctx, id, previous)
	}
	if net.ParseIP(id) != nil {
		return nil, nil, &issueError{code: ReasonDNSConfigInvalid, err: errors.New("DNS-01 只能给域名申请证书，IP 地址请用 HTTP-01")}
	}
	name := canonicalDNSProvider(dns.Provider)
	if name == "" {
		return nil, nil, &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("不支持的 DNS 托管商 %q", dns.Provider)}
	}
	err = withDNSEnv(name, dns.Env, func() error {
		provider, err := newDNSProvider(name)
		if err != nil {
			return err
		}
		is.client.Challenge.ResetSolvers()
		if err := is.client.Challenge.SetDNS01Provider(provider, is.dnsOpts...); err != nil {
			return err
		}
		certPEM, keyPEM, err = is.order(ctx, id, previous)
		return err
	})
	if err != nil {
		return nil, nil, dnsIssueError(err)
	}
	return certPEM, keyPEM, nil
}

// dnsIssueError 给 DNS-01 的失败定原因码：已带码的（配置无效）原样；CA 自己报的问题（限频、验证失败等）交给 classify；
// 其余里，托管商写 TXT 记录失败的（lego 报 "error presenting token"），或写了却在等待时限内没在权威服务器上可见的
// （lego 的等待错误带 "dns01: " 前缀），归 ReasonDNSProviderFailed，不让它落进"连不上 ACME"或"未知"里误导排查。
func dnsIssueError(err error) error {
	var ie *issueError
	if errors.As(err, &ie) {
		return err
	}
	var rate *acme.RateLimitedError
	var prob *acme.ProblemDetails
	if errors.As(err, &rate) || errors.As(err, &prob) {
		return err
	}
	if text := err.Error(); strings.Contains(text, "error presenting token") || strings.Contains(text, "dns01: ") {
		return &issueError{code: ReasonDNSProviderFailed, err: err}
	}
	return err
}

// order 向 CA 下单并取回证书，调用前验证器已装好。
func (is *issuer) order(ctx context.Context, id string, previous *x509.Certificate) (certPEM, keyPEM []byte, err error) {
	req := certificate.ObtainRequest{
		Domains: []string{id},
		KeyType: certcrypto.EC256,
		Bundle:  true,
		Profile: profileFor(id),
	}
	if previous != nil {
		replaces, err := api.MakeARICertID(previous)
		if err != nil {
			return nil, nil, err
		}
		req.ReplacesCertID = replaces
	}

	res, err := is.client.Certificate.Obtain(ctx, req)
	if err != nil {
		var replaced *acme.AlreadyReplacedError
		if errors.As(err, &replaced) && req.ReplacesCertID != "" {
			req.ReplacesCertID = ""
			res, err = is.client.Certificate.Obtain(ctx, req)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return res.Certificate, res.PrivateKey, nil
}

func (is *issuer) renewalInfo(ctx context.Context, leaf *x509.Certificate, now time.Time) (renewAt time.Time, pollAfter time.Duration, err error) {
	info, err := is.client.Certificate.GetRenewalInfo(ctx, leaf)
	if err != nil {
		return time.Time{}, 0, err
	}

	if t := info.ShouldRenewAt(now, ariPollInterval); t != nil {
		renewAt = *t
	} else {
		renewAt = info.SuggestedWindow.Start
	}

	if info.RetryAfter > 0 {
		pollAfter = info.RetryAfter
	} else {
		pollAfter = ariPollInterval
	}
	return renewAt, pollAfter, nil
}
