package node

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// fakeCerts 实现 CertManager，供证书编排测试用。
type fakeCerts struct {
	mu sync.Mutex

	certs      map[string]*tls.Certificate
	status     map[string]core.CertStatus
	wantCalls  [][]string
	wantFull   [][]core.CertWant // 每次 Want 收到的完整需求（含验证方式）
	purgeCount int
	updates    chan string
}

func newFakeCerts() *fakeCerts {
	return &fakeCerts{
		certs:   make(map[string]*tls.Certificate),
		status:  make(map[string]core.CertStatus),
		updates: make(chan string, 8),
	}
}

func (f *fakeCerts) Certificate(id string) (*tls.Certificate, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.certs[id]
	return c, ok
}

func (f *fakeCerts) Want(wants []core.CertWant) {
	ids := make([]string, 0, len(wants))
	for _, w := range wants {
		ids = append(ids, w.Identifier)
	}
	f.mu.Lock()
	f.wantCalls = append(f.wantCalls, ids)
	f.wantFull = append(f.wantFull, append([]core.CertWant(nil), wants...))
	f.mu.Unlock()
}

// lastWantFull 返回最近一次 Want 收到的完整需求。
func (f *fakeCerts) lastWantFull() []core.CertWant {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.wantFull) == 0 {
		return nil
	}
	return f.wantFull[len(f.wantFull)-1]
}

func (f *fakeCerts) Status(id string) core.CertStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.status[id]; ok {
		return st
	}
	return core.CertStatus{Identifier: id}
}

func (f *fakeCerts) Updates() <-chan string { return f.updates }

func (f *fakeCerts) Purge() error {
	f.mu.Lock()
	f.purgeCount++
	f.certs = make(map[string]*tls.Certificate)
	f.status = make(map[string]core.CertStatus)
	f.mu.Unlock()
	return nil
}

func (f *fakeCerts) setCert(id string, cert *tls.Certificate) {
	f.mu.Lock()
	f.certs[id] = cert
	f.mu.Unlock()
}

func (f *fakeCerts) setStatus(id string, st core.CertStatus) {
	f.mu.Lock()
	st.Identifier = id
	f.status[id] = st
	f.mu.Unlock()
}

func (f *fakeCerts) lastWant() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.wantCalls) == 0 {
		return nil
	}
	return f.wantCalls[len(f.wantCalls)-1]
}

func newCertTestServer(t *testing.T) (*testServer, *fakeCerts) {
	t.Helper()
	ts := newTestServer(t, newFakeKernel(), "")
	fake := newFakeCerts()
	ts.certs = fake
	ts.welcome()
	return ts, fake
}

func acmeNodeConfig(t *testing.T, id, identifier string) *nodev1.NodeConfig {
	t.Helper()
	return nodeConfig(t, id, "trojan", map[string]any{
		"server_port":     443,
		"cert_mode":       "acme",
		"cert_identifier": identifier,
	})
}

func runtimeInHeartbeat(ts *testServer, nodeID string) *nodev1.NodeRuntime {
	hb := ts.link.lastHeartbeat()
	if hb == nil {
		return nil
	}
	for _, rt := range hb.Nodes {
		if rt.NodeId == nodeID {
			return rt
		}
	}
	return nil
}

func writeTestCertPEM(t *testing.T, dir string) (certPath, keyPath string, notAfter time.Time) {
	t.Helper()
	notAfter = time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	certPath, keyPath = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	writeCertPair(t, certPath, keyPath, notAfter)
	return certPath, keyPath, notAfter
}

// writeCertPair 生成一对新的自签证书与私钥写进两个文件，返回私钥（测试里用来造「证书与私钥对不上」）。
func writeCertPair(t *testing.T, certPath, keyPath string, notAfter time.Time) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	writeCertFor(t, certPath, key, notAfter)
	keyDER, err := x509.MarshalECPrivateKey(key)
	must(t, err)
	must(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600))
	return key
}

// writeCertFor 只写证书文件：给 key 的公钥签一张到 notAfter 的自签证书。
func writeCertFor(t *testing.T, certPath string, key *ecdsa.PrivateKey, notAfter time.Time) {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(notAfter.Unix()),
		Subject:      pkix.Name{CommonName: "node1.example.com"},
		NotBefore:    time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	must(t, err)
	must(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
}

func TestCertWantCollectsACMEIdentifiers(t *testing.T) {
	ts, fake := newCertTestServer(t)
	n1 := acmeNodeConfig(t, "n1", "node1.example.com")
	n2 := acmeNodeConfig(t, "n2", "node1.example.com")
	n3 := portConfig(t, "n3", "trojan", 4443)
	ts.config(n1, n2, n3)
	got := fake.lastWant()
	sort.Strings(got)
	assertStrings(t, "Want", got, "node1.example.com")
}

// 换证书名字而新证书还没到时，旧配置继续服务，它的证书也得留在 Want 里照常续期；新配置装上后旧名字才退出（certs 审查 M1）。
func TestCertWantKeepsServingIdentifierUntilSwitched(t *testing.T) {
	ts, fake := newCertTestServer(t)
	fake.setCert("a.example.com", &tls.Certificate{})
	ts.config(acmeNodeConfig(t, "n1", "a.example.com"))
	assertStrings(t, "装上 A 后 Want", sortedCopy(fake.lastWant()), "a.example.com")

	ts.config(acmeNodeConfig(t, "n1", "b.example.com"))
	assertStrings(t, "B 未到时 Want", sortedCopy(fake.lastWant()), "a.example.com", "b.example.com")

	fake.setCert("b.example.com", &tls.Certificate{})
	ts.onCertReady("b.example.com")
	assertStrings(t, "B 装上后 Want", sortedCopy(fake.lastWant()), "b.example.com")
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func dnsNodeConfig(t *testing.T, id, identifier, provider, token string) *nodev1.NodeConfig {
	t.Helper()
	return nodeConfig(t, id, "trojan", map[string]any{
		"server_port":     443,
		"cert_mode":       "acme",
		"cert_identifier": identifier,
		"cert_challenge":  "dns",
		"dns_provider":    provider,
		"dns_env":         map[string]any{"CLOUDFLARE_DNS_API_TOKEN": token},
	})
}

// DNS-01 的托管商和凭据随配置文档交给证书管理；没选 dns 的节点仍是 HTTP-01。
func TestCertWantCarriesDNSChallenge(t *testing.T) {
	ts, fake := newCertTestServer(t)
	ts.config(
		dnsNodeConfig(t, "n1", "wild.example.com", "cloudflare", "tok-secret-1234"),
		acmeNodeConfig(t, "n2", "web.example.com"),
	)
	byID := map[string]core.CertWant{}
	for _, w := range fake.lastWantFull() {
		byID[w.Identifier] = w
	}
	dns := byID["wild.example.com"].DNS
	if dns == nil || dns.Provider != "cloudflare" || dns.Env["CLOUDFLARE_DNS_API_TOKEN"] != "tok-secret-1234" {
		t.Fatalf("DNS 配置没传到证书管理: %+v", byID["wild.example.com"])
	}
	if web, ok := byID["web.example.com"]; !ok || web.DNS != nil {
		t.Fatalf("没选 dns 的节点应走 HTTP-01: %+v", web)
	}
}

// 换了托管商凭据的新配置在旧配置还在服务期间也要先登记新的验证方式；旧配置的需求只在新配置没覆盖该标识符时才保留。
func TestCertWantDNSChangeUsesNewConfig(t *testing.T) {
	ts, fake := newCertTestServer(t)
	fake.setCert("wild.example.com", &tls.Certificate{})
	ts.config(dnsNodeConfig(t, "n1", "wild.example.com", "cloudflare", "old-token-1111"))
	ts.config(dnsNodeConfig(t, "n1", "wild.example.com", "cloudflare", "new-token-2222"))
	var got *core.DNSChallenge
	for _, w := range fake.lastWantFull() {
		if w.Identifier == "wild.example.com" {
			got = w.DNS
		}
	}
	if got == nil || got.Env["CLOUDFLARE_DNS_API_TOKEN"] != "new-token-2222" {
		t.Fatalf("应使用新配置的凭据: %+v", got)
	}
}

// 心跳里的证书状态只带标识符、到期、原因码与详情，凭据值任何时候都不能出现在上报里。
func TestHeartbeatNeverCarriesDNSSecret(t *testing.T) {
	ts, fake := newCertTestServer(t)
	nc := dnsNodeConfig(t, "n1", "wild.example.com", "cloudflare", "tok-secret-1234")
	fake.setStatus("wild.example.com", core.CertStatus{ErrorCode: "dns_provider_failed", ErrorDetail: "401 from provider"})
	ts.config(nc)
	ts.sendHeartbeat()
	hb := ts.link.lastHeartbeat()
	if hb == nil {
		t.Fatal("没有心跳")
	}
	if strings.Contains(hb.String(), "tok-secret-1234") {
		t.Fatalf("心跳里出现了凭据: %s", hb.String())
	}
}

func TestCertPendingDoesNotTouchKernel(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	fake := newFakeCerts()
	ts.certs = fake
	ts.welcome()
	nc := acmeNodeConfig(t, "n1", "node1.example.com")
	ts.config(nc)
	if k.port("n1") != 0 {
		t.Fatal("证书没到不应装入站")
	}
	wantAck := "CONFIG_PHASE_FAILED:" + nc.ContentSha256[:8] + ":cert_pending"
	assertStrings(t, "回执", ts.link.acks("n1"), wantAck)
	ts.sendHeartbeat()
	rt := runtimeInHeartbeat(ts, "n1")
	if rt == nil {
		t.Fatal("没有心跳")
	}
	if rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_DOWN || rt.Reason != core.ReasonCertPending {
		t.Fatalf("状态 = %v %q，期望 DOWN cert_pending", rt.Status, rt.Reason)
	}
	if rt.Cert == nil || rt.Cert.Identifier != "node1.example.com" {
		t.Fatalf("Cert = %v", rt.Cert)
	}
}

func TestCertReadyInstallsImmediately(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	fake := newFakeCerts()
	ts.certs = fake
	ts.welcome()
	nc := acmeNodeConfig(t, "n1", "node1.example.com")
	ts.config(nc)
	fake.setCert("node1.example.com", &tls.Certificate{})
	ts.onCertReady("node1.example.com")
	if k.port("n1") != 443 {
		t.Fatalf("入站端口 = %d", k.port("n1"))
	}
	sw := "CONFIG_PHASE_SWITCHED:" + nc.ContentSha256[:8]
	assertStrings(t, "回执", ts.link.acks("n1"), "CONFIG_PHASE_FAILED:"+nc.ContentSha256[:8]+":cert_pending", sw)
}

func TestCertPendingKeepsOldConfigServing(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	fake := newFakeCerts()
	ts.certs = fake
	ts.welcome()
	fileNC := portConfig(t, "n1", "trojan", 443)
	ts.config(fileNC)
	if k.port("n1") != 443 || k.protocol("n1") != "trojan" {
		t.Fatal("file 入站没装上")
	}
	acmeNC := acmeNodeConfig(t, "n1", "node1.example.com")
	ts.config(acmeNC)
	if k.port("n1") != 443 || k.protocol("n1") != "trojan" {
		t.Fatal("旧入站应仍在服务")
	}
	ts.sendHeartbeat()
	rt := runtimeInHeartbeat(ts, "n1")
	if rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_DEGRADED || rt.Reason != core.ReasonCertPending {
		t.Fatalf("状态 = %v %q", rt.Status, rt.Reason)
	}
}

func TestCertExpiredReportsDegraded(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	fake := newFakeCerts()
	ts.certs = fake
	ts.welcome()
	nc := acmeNodeConfig(t, "n1", "node1.example.com")
	expired := ts.clock.now().Add(-time.Hour)
	future := ts.clock.now().Add(24 * time.Hour)
	fake.setCert("node1.example.com", &tls.Certificate{})
	fake.setStatus("node1.example.com", core.CertStatus{NotAfter: expired})
	ts.config(nc)
	ts.sendHeartbeat()
	rt := runtimeInHeartbeat(ts, "n1")
	if rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_DEGRADED || rt.Reason != core.ReasonCertExpired {
		t.Fatalf("过期：状态 = %v %q", rt.Status, rt.Reason)
	}
	fake.setStatus("node1.example.com", core.CertStatus{NotAfter: future})
	ts.sendHeartbeat()
	rt = runtimeInHeartbeat(ts, "n1")
	if rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING {
		t.Fatalf("未过期：状态 = %v", rt.Status)
	}
	if rt.Cert == nil || rt.Cert.NotAfterUnix != future.Unix() {
		t.Fatalf("Cert.NotAfterUnix = %d，期望 %d", rt.Cert.GetNotAfterUnix(), future.Unix())
	}
}

func TestCertStatusForFileNode(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, notAfter := writeTestCertPEM(t, dir)
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()
	nc := nodeConfig(t, "n1", "trojan", map[string]any{
		"server_port": 445,
		"cert_path":   certPath,
		"key_path":    keyPath,
	})
	ts.config(nc)
	ts.sendHeartbeat()
	rt := runtimeInHeartbeat(ts, "n1")
	if rt.Cert == nil || rt.Cert.Identifier != "" || rt.Cert.NotAfterUnix != notAfter.Unix() {
		t.Fatalf("Cert = %v，期望 NotAfter %d", rt.Cert, notAfter.Unix())
	}
}

// 手填证书在节点机上换了（内核会热换），心跳要报换上去的那张的到期时间：旧证书过期后不能再报 cert_expired。
// 只换了证书、私钥还是旧的（内核加载失败、继续用旧证书），以及文件暂时不在时，保留上一次的值。
func TestFileCertNotAfterFollowsReplacedFiles(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	expired := ts.clock.now().Add(-time.Hour).UTC().Truncate(time.Second)
	renewed := ts.clock.now().Add(90 * 24 * time.Hour).UTC().Truncate(time.Second)
	writeCertPair(t, certPath, keyPath, expired)
	ts.welcome()
	ts.config(nodeConfig(t, "n1", "trojan", map[string]any{"server_port": 445, "cert_path": certPath, "key_path": keyPath}))

	beat := func() *nodev1.NodeRuntime {
		t.Helper()
		ts.sendHeartbeat()
		return runtimeInHeartbeat(ts, "n1")
	}
	if rt := beat(); rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_DEGRADED || rt.Reason != core.ReasonCertExpired || rt.GetCert().GetNotAfterUnix() != expired.Unix() {
		t.Fatalf("旧证书已过期：状态 = %v %q，到期 %d", rt.Status, rt.Reason, rt.GetCert().GetNotAfterUnix())
	}

	// certbot 续期：证书与私钥一起换成新的一对
	writeCertPair(t, certPath, keyPath, renewed)
	if rt := beat(); rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING || rt.GetCert().GetNotAfterUnix() != renewed.Unix() {
		t.Fatalf("换证书后：状态 = %v %q，到期 %d，期望 RUNNING 与 %d", rt.Status, rt.Reason, rt.GetCert().GetNotAfterUnix(), renewed.Unix())
	}

	// 只换了证书（私钥还是上一对的）：对不上，保留上一次的到期时间
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	writeCertFor(t, certPath, otherKey, renewed.Add(365*24*time.Hour))
	if rt := beat(); rt.GetCert().GetNotAfterUnix() != renewed.Unix() {
		t.Fatalf("证书与私钥对不上时应保留 %d，得到 %d", renewed.Unix(), rt.GetCert().GetNotAfterUnix())
	}

	// 文件暂时不在（正在替换）：同样保留
	must(t, os.Remove(certPath))
	if rt := beat(); rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING || rt.GetCert().GetNotAfterUnix() != renewed.Unix() {
		t.Fatalf("文件不在时应保留 %d，得到 %v %d", renewed.Unix(), rt.Status, rt.GetCert().GetNotAfterUnix())
	}

	// 换成一对已过期的：内核继续用还有效的那张，心跳也照报它、不报 cert_expired
	writeCertPair(t, certPath, keyPath, expired)
	if rt := beat(); rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_RUNNING || rt.GetCert().GetNotAfterUnix() != renewed.Unix() {
		t.Fatalf("新的一对已过期时应保留还有效的 %d，得到 %v %q %d", renewed.Unix(), rt.Status, rt.Reason, rt.GetCert().GetNotAfterUnix())
	}
}

func TestTombstonePurgesCerts(t *testing.T) {
	ts, fake := newCertTestServer(t)
	ts.config(acmeNodeConfig(t, "n1", "node1.example.com"))
	ts.handleEvent(panel.Event{Kind: panel.EventTombstone, Reason: "x"})
	if fake.purgeCount != 1 {
		t.Fatalf("Purge 次数 = %d", fake.purgeCount)
	}
}

func TestNilCertManagerReportsPending(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	ts.welcome()
	nc := acmeNodeConfig(t, "n1", "node1.example.com")
	ts.config(nc)
	wantAck := "CONFIG_PHASE_FAILED:" + nc.ContentSha256[:8] + ":cert_pending"
	assertStrings(t, "回执", ts.link.acks("n1"), wantAck)
	ts.sendHeartbeat()
	rt := runtimeInHeartbeat(ts, "n1")
	if rt.Cert == nil || rt.Cert.Identifier != "node1.example.com" {
		t.Fatalf("Cert = %v", rt.Cert)
	}
}

// 冷启动时缓存的 acme 证书不在：节点先记进坏版本台账，证书一到就装上，不必等面板连上（certs 审查 S4）。
func TestColdStartWaitsForCertThenInstalls(t *testing.T) {
	dir := t.TempDir()
	first := newTestServer(t, newFakeKernel(), dir)
	firstCerts := newFakeCerts()
	firstCerts.setCert("node1.example.com", &tls.Certificate{})
	first.certs = firstCerts
	first.welcome()
	nc := acmeNodeConfig(t, "n1", "node1.example.com")
	first.config(nc)
	first.usersFull("n1", "u-1", "alice-uuid-0001")
	first.report()
	if !first.node(t, "n1").started {
		t.Fatal("证书在时节点没起来")
	}

	k := newFakeKernel()
	restarted := newTestServer(t, k, dir)
	fake := newFakeCerts()
	restarted.certs = fake
	restarted.Start()
	n := restarted.node(t, "n1")
	if n.started || k.port("n1") != 0 {
		t.Fatal("证书不在时不应装入站")
	}
	assertStrings(t, "证书需求", fake.lastWant(), "node1.example.com")

	fake.setCert("node1.example.com", &tls.Certificate{})
	restarted.onCertReady("node1.example.com")
	if !n.started || k.port("n1") != 443 {
		t.Fatalf("证书到了没装上：started=%v port=%d", n.started, k.port("n1"))
	}
	// 面板还没连上：照冷启动的做法带落盘名单，算靠缓存服务
	assertStrings(t, "名单", k.uuids("n1"), "alice-uuid-0001")
	if rt := n.runtime(time.Time{}); rt.Status != nodev1.RuntimeStatus_RUNTIME_STATUS_DEGRADED || rt.Reason != reasonServingCached {
		t.Fatalf("面板确认前状态 = %v", rt)
	}
}
