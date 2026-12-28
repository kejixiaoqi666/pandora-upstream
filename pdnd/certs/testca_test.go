package certs

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/letsencrypt/pebble/v2/acme"
	"github.com/letsencrypt/pebble/v2/ca"
	pebblecore "github.com/letsencrypt/pebble/v2/core"
	"github.com/letsencrypt/pebble/v2/db"
	"github.com/letsencrypt/pebble/v2/va"
	"github.com/letsencrypt/pebble/v2/wfe"
	"github.com/miekg/dns"

	"github.com/aegispanel/nodeagent/core"
)

// testCA 是进程内的 pebble，外面包一层记账与注错。
type testCA struct {
	srv   *httptest.Server
	dir   string // 目录 URL：srv.URL + wfe.DirectoryPath
	roots *x509.CertPool
	store *db.MemoryStore
	// httpPort 是 pebble VA 访问标识符 HTTP-01 时连的端口。
	httpPort int
	// managerHTTPPort 非 0 时 Manager 监听该端口；为 0 时与 httpPort 相同（见 TestManagerValidationFailedBacksOff）。
	managerHTTPPort int

	mu        sync.Mutex
	newOrders int
	replaces  []string // 每张新订单 payload 里的 replaces（没有记 "")
	profiles  []string // 每张新订单 payload 里的 profile（没有记 "")
	reject429 string   // 非空时新订单回 429，值是 Retry-After 秒数
	// reject503Account 非空时注册账户回 503，值是 Retry-After 秒数
	reject503Account string
	// onNewAccount 非空时在 pebble 处理注册账户请求之前调用（注册期间插入别的动作）
	onNewAccount func()
	// onNewOrder 非空时在 pebble 处理新订单请求之前调用（下单期间插入别的动作）
	onNewOrder func()
}

// startTestCA 起 pebble。withShortlived 为假时不配 shortlived 档；dnsAddr 为空时 VA 用系统解析。
func startTestCA(t *testing.T, withShortlived bool, dnsAddr string) *testCA {
	t.Helper()
	t.Setenv("PEBBLE_VA_NOSLEEP", "1")
	t.Setenv("PEBBLE_WFE_NONCEREJECT", "0")
	t.Setenv("PEBBLE_AUTHZREUSE", "0")

	httpPort := reservePort(t)

	logger := log.New(io.Discard, "", 0)
	store := db.NewMemoryStore()

	profiles := map[string]ca.Profile{
		"classic": {
			Description:    "classic",
			ValidityPeriod: uint64(90 * 24 * time.Hour / time.Second),
		},
	}
	if withShortlived {
		profiles["shortlived"] = ca.Profile{
			Description:    "shortlived",
			ValidityPeriod: uint64(160 * time.Hour / time.Second),
		}
	}

	authority := ca.New(logger, store, "", "ecdsa", 0, 1, profiles)
	validator := va.New(logger, httpPort, 0, false, dnsAddr, store)
	front := wfe.New(logger, store, validator, authority, []string{"pebble.letsencrypt.org"}, false, false, 0, 0)
	inner := front.Handler()

	c := &testCA{
		store:    store,
		httpPort: httpPort,
	}
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isNewOrder := strings.HasSuffix(r.URL.Path, "/order-plz") && r.Method == http.MethodPost
		c.mu.Lock()
		reject := c.reject429
		onNewAccount := c.onNewAccount
		reject503Account := c.reject503Account
		onNewOrder := c.onNewOrder
		c.mu.Unlock()
		if onNewOrder != nil && isNewOrder {
			onNewOrder()
		}
		isNewAccount := strings.HasSuffix(r.URL.Path, "/sign-me-up") && r.Method == http.MethodPost
		if onNewAccount != nil && isNewAccount {
			onNewAccount()
		}
		if reject503Account != "" && isNewAccount {
			w.Header().Set("Content-Type", "application/problem+json")
			w.Header().Set("Retry-After", reject503Account)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"type":"urn:ietf:params:acme:error:serverInternal","detail":"service unavailable","status":503}`))
			return
		}

		if isNewOrder {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if reject != "" {
				w.Header().Set("Content-Type", "application/problem+json")
				w.Header().Set("Retry-After", reject)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"type":"urn:ietf:params:acme:error:rateLimited","detail":"too many new orders","status":429}`))
				return
			}
			repl, prof := jwsOrderFields(body)
			c.mu.Lock()
			c.newOrders++
			c.replaces = append(c.replaces, repl)
			c.profiles = append(c.profiles, prof)
			c.mu.Unlock()
		}
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/authZ/") {
			c.awaitValidation(path.Base(r.URL.Path))
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(c.srv.Close)
	c.dir = c.srv.URL + wfe.DirectoryPath
	c.roots = x509.NewCertPool()
	c.roots.AddCert(c.srv.Certificate())
	return c
}

// awaitValidation 在回 authz 之前等 pebble 验证完正在验证的挑战。pebble 的挑战应答不带
// Retry-After，lego 一旦查到 pending 就按缺省 5 秒退避再查；机器忙时验证晚一点就白等几秒。
func (c *testCA) awaitValidation(authzID string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		authz := c.store.GetAuthorizationByID(authzID)
		if authz == nil {
			return
		}
		authz.RLock()
		chals := append([]*pebblecore.Challenge(nil), authz.Challenges...)
		authz.RUnlock()
		processing := false
		for _, ch := range chals {
			ch.RLock()
			processing = processing || ch.Status == acme.StatusProcessing
			ch.RUnlock()
		}
		if !processing {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (c *testCA) stats() (newOrders int, replaces, profiles []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.newOrders, append([]string(nil), c.replaces...), append([]string(nil), c.profiles...)
}

func (c *testCA) set429(retryAfterSeconds string) {
	c.mu.Lock()
	c.reject429 = retryAfterSeconds
	c.mu.Unlock()
}

// settle 等 pebble 把刚签出的证书登记完再返回（见旧集成测试注释）。
func (c *testCA) settle(t *testing.T, serial, replacedSerial string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ok := true
		if _, err := c.store.GetOrderByIssuedSerial(serial); err != nil {
			ok = false
		}
		if replacedSerial != "" {
			ord, err := c.store.GetOrderByIssuedSerial(replacedSerial)
			if err != nil {
				ok = false
			} else {
				ord.RLock()
				replaced := ord.IsReplaced
				ord.RUnlock()
				if !replaced {
					ok = false
				}
			}
		}
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pebble 未在时限内登记 serial=%q replaced=%q", serial, replacedSerial)
}

func jwsOrderFields(body []byte) (replaces, profile string) {
	var jws struct {
		Payload string `json:"payload"`
	}
	if json.Unmarshal(body, &jws) != nil {
		return "", ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(jws.Payload)
	if err != nil {
		return "", ""
	}
	var p struct {
		Replaces string `json:"replaces"`
		Profile  string `json:"profile"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Replaces, p.Profile
}

// serialHex 与 pebble db 里 ordersByIssuedSerial 的键一致：证书序列号字节的十六进制小写。
func serialHex(leaf *x509.Certificate) string {
	return hex.EncodeToString(leaf.SerialNumber.Bytes())
}

func newTestManager(t *testing.T, ca *testCA, dir string, clock *fakeClock) *Manager {
	t.Helper()
	port := ca.httpPort
	if ca.managerHTTPPort != 0 {
		port = ca.managerHTTPPort
	}
	m, err := New(Options{
		Dir:          dir,
		DirectoryURL: ca.dir,
		HTTPPort:     port,
		RootCAs:      ca.roots,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:          clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Now()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeDNS 是进程内权威 DNS，答 A 与 TXT 记录；pebble VA 经 TCP 查询。TXT 给 DNS-01 验证用。
type fakeDNS struct {
	mu      sync.Mutex
	a       map[string]string   // fqdn（小写、无末尾点）→ IPv4 文本
	txt     map[string][]string // fqdn（小写、无末尾点）→ TXT 值
	address string
}

func startFakeDNS(t *testing.T) *fakeDNS {
	t.Helper()
	f := &fakeDNS{a: map[string]string{}, txt: map[string][]string{}}
	var (
		pc  net.PacketConn
		ln  net.Listener
		err error
	)
	for i := 0; i < 20; i++ {
		if pc, err = net.ListenPacket("udp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		if ln, err = net.Listen("tcp", pc.LocalAddr().String()); err == nil {
			break
		}
		_ = pc.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	f.address = pc.LocalAddr().String()
	udp := &dns.Server{PacketConn: pc, Handler: f}
	tcp := &dns.Server{Listener: ln, Handler: f}
	go func() { _ = udp.ActivateAndServe() }()
	go func() { _ = tcp.ActivateAndServe() }()
	t.Cleanup(func() { _ = udp.Shutdown(); _ = tcp.Shutdown() })
	return f
}

func (f *fakeDNS) setA(name, ip string) {
	f.mu.Lock()
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	f.a[name] = ip
	f.mu.Unlock()
}

func (f *fakeDNS) addr() string { return f.address }

// addTXT 加一条 TXT 记录；removeTXT 删掉（DNS-01 验证完 CleanUp 时调）。
func (f *fakeDNS) addTXT(name, value string) {
	f.mu.Lock()
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	f.txt[name] = append(f.txt[name], value)
	f.mu.Unlock()
}

func (f *fakeDNS) removeTXT(name, value string) {
	f.mu.Lock()
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	var kept []string
	for _, v := range f.txt[name] {
		if v != value {
			kept = append(kept, v)
		}
	}
	f.txt[name] = kept
	f.mu.Unlock()
}

func (f *fakeDNS) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	m := new(dns.Msg)
	m.SetReply(req)
	m.Authoritative = true
	if len(req.Question) != 1 {
		_ = w.WriteMsg(m)
		return
	}
	q := req.Question[0]
	name := strings.TrimSuffix(strings.ToLower(q.Name), ".")
	f.mu.Lock()
	if q.Qtype == dns.TypeTXT {
		for _, value := range f.txt[name] {
			m.Answer = append(m.Answer, &dns.TXT{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 1},
				Txt: []string{value},
			})
		}
	}
	if q.Qtype == dns.TypeA {
		if ipStr, ok := f.a[name]; ok {
			if ip := net.ParseIP(ipStr); ip != nil && ip.To4() != nil {
				m.Answer = append(m.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   ip.To4(),
				})
			}
		}
	}
	f.mu.Unlock()
	_ = w.WriteMsg(m)
}

func useIdentityJitter(t *testing.T) {
	old := jitter
	jitter = func(d time.Duration) time.Duration { return d }
	t.Cleanup(func() { jitter = old })
}

// wantIDs 把标识符列表变成走 HTTP-01 的证书需求（老用例都是这种）。
func wantIDs(ids ...string) []core.CertWant {
	out := make([]core.CertWant, 0, len(ids))
	for _, id := range ids {
		out = append(out, core.CertWant{Identifier: id})
	}
	return out
}
