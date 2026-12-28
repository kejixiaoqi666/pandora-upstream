package certs

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func runUntilIdle(t *testing.T, m *Manager, ctx context.Context, clock *fakeClock) {
	t.Helper()
	now := clock.Now()
	for i := 0; i < 10; i++ {
		next := m.step(ctx)
		// 零值：没有任何待办（例如证书都回收了）
		if next.IsZero() || next.After(now) {
			return
		}
	}
	t.Fatal("runUntilIdle: 10 次 step 仍未空闲")
}

func leafFromManager(t *testing.T, m *Manager, id string) *x509.Certificate {
	t.Helper()
	cert, ok := m.Certificate(id)
	if !ok {
		t.Fatal("没有证书")
	}
	if cert.Leaf != nil {
		return cert.Leaf
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestManagerIssuesIPCertificate(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)

	leaf := leafFromManager(t, m, "127.0.0.1")
	if !slices.ContainsFunc(leaf.IPAddresses, func(ip net.IP) bool { return ip.String() == "127.0.0.1" }) {
		t.Fatalf("叶子 IP = %v", leaf.IPAddresses)
	}

	orders, replaces, profiles := ca.stats()
	if orders != 1 || len(replaces) != 1 || replaces[0] != "" || len(profiles) != 1 || profiles[0] != ProfileShortlived {
		t.Fatalf("stats: orders=%d replaces=%v profiles=%v", orders, replaces, profiles)
	}

	select {
	case id := <-m.Updates():
		if id != "127.0.0.1" {
			t.Fatalf("Updates: %q", id)
		}
	default:
		t.Fatal("Updates 应能非阻塞读到 id")
	}

	st := m.Status("127.0.0.1")
	if st.ErrorCode != "" || st.NotAfter.IsZero() || st.NextAttempt.IsZero() {
		t.Fatalf("Status: %+v", st)
	}

	keyPath := filepath.Join(dir, "certs", "127.0.0.1", bundleFile)
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("bundle.pem perm = %o", fi.Mode().Perm())
	}
	certDir := filepath.Join(dir, "certs", "127.0.0.1")
	fi, err = os.Stat(certDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("cert dir perm = %o", fi.Mode().Perm())
	}
	acctPath := filepath.Join(dir, "account.json")
	fi, err = os.Stat(acctPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("account.json perm = %o", fi.Mode().Perm())
	}
}

func TestManagerIssuesDomainCertificate(t *testing.T) {
	useIdentityJitter(t)
	dns := startFakeDNS(t)
	dns.setA("node1.example.com", "127.0.0.1")
	ca := startTestCA(t, true, dns.addr())
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("node1.example.com"))
	m.step(ctx)

	leaf := leafFromManager(t, m, "node1.example.com")
	if !slices.Contains(leaf.DNSNames, "node1.example.com") {
		t.Fatalf("DNSNames = %v", leaf.DNSNames)
	}
	_, _, profiles := ca.stats()
	if len(profiles) != 1 || profiles[0] != "" {
		t.Fatalf("profile = %v", profiles)
	}
}

func TestManagerReusesCertificateAfterRestart(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m1 := newTestManager(t, ca, dir, clock)
	ctx := context.Background()
	m1.Want(wantIDs("127.0.0.1"))
	m1.step(ctx)
	if _, ok := m1.Certificate("127.0.0.1"); !ok {
		t.Fatal("首签失败")
	}
	acctBefore, err := os.ReadFile(filepath.Join(dir, "account.json"))
	if err != nil {
		t.Fatal(err)
	}

	m2 := newTestManager(t, ca, dir, clock)
	m2.Want(wantIDs("127.0.0.1"))
	if _, ok := m2.Certificate("127.0.0.1"); !ok {
		t.Fatal("重启后应立刻有证书")
	}

	clock.Add(time.Minute)
	runUntilIdle(t, m2, ctx, clock)
	orders, _, _ := ca.stats()
	if orders != 1 {
		t.Fatalf("新订单数 = %d, want 1", orders)
	}
	acctAfter, err := os.ReadFile(filepath.Join(dir, "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(acctBefore, acctAfter) {
		t.Fatal("account.json 不应因第二个 Manager 而变")
	}
}

func TestManagerRenewsWithReplaces(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	firstLeaf := leafFromManager(t, m, "127.0.0.1")
	firstSerial := firstLeaf.SerialNumber
	select {
	case <-m.Updates():
	default:
	}
	ca.settle(t, serialHex(firstLeaf), "")

	renewAt := m.Status("127.0.0.1").NextAttempt
	clock.Add(renewAt.Sub(clock.Now()) + time.Minute)
	// 只走一步：pebble 按真实时间给新证书的有效期与 ARI 窗口，假时钟已拨到真实时间之后约百小时，
	// 新证书的续期时刻也落在假「现在」之前，用 runUntilIdle 会一直续下去（生产里时钟是真的，不会这样）
	m.step(ctx)

	orders, replaces, _ := ca.stats()
	if orders != 2 || len(replaces) < 2 || replaces[1] == "" {
		t.Fatalf("续期: orders=%d replaces=%v", orders, replaces)
	}
	secondLeaf := leafFromManager(t, m, "127.0.0.1")
	if secondLeaf.SerialNumber.Cmp(firstSerial) == 0 {
		t.Fatal("续期后序列号应变化")
	}
	select {
	case id := <-m.Updates():
		if id != "127.0.0.1" {
			t.Fatalf("Updates: %q", id)
		}
	default:
		t.Fatal("续期后 Updates 应再收到一次")
	}
}

func TestManagerChallengePortBusy(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(ca.httpPort)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	before := clock.Now()
	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)

	st := m.Status("127.0.0.1")
	if st.ErrorCode != ReasonChallengePortBusy {
		t.Fatalf("ErrorCode = %q", st.ErrorCode)
	}
	orders, _, _ := ca.stats()
	if orders != 0 {
		t.Fatalf("新订单数 = %d", orders)
	}
	wantNext := before.Add(portBusyRetry)
	if st.NextAttempt.Sub(wantNext).Abs() > 2*time.Second {
		t.Fatalf("NextAttempt = %v want ~%v", st.NextAttempt, wantNext)
	}
}

func TestManagerValidationFailedBacksOff(t *testing.T) {
	useIdentityJitter(t)
	// VA 连 managerHTTPPort，Manager 在另一端口监听，HTTP-01 验不过。
	ca := startTestCA(t, true, "")
	ca.managerHTTPPort = reservePort(t)

	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	st := m.Status("127.0.0.1")
	if st.ErrorCode != ReasonValidationFailed {
		t.Fatalf("ErrorCode = %q", st.ErrorCode)
	}
	want15 := clock.Now().Add(firstRetry)
	if st.NextAttempt.Sub(want15).Abs() > 2*time.Second {
		t.Fatalf("NextAttempt = %v want ~%v", st.NextAttempt, want15)
	}

	clock.Add(st.NextAttempt.Sub(clock.Now()))
	m.step(ctx)
	st = m.Status("127.0.0.1")
	want30 := clock.Now().Add(2 * firstRetry)
	if st.NextAttempt.Sub(want30).Abs() > 2*time.Second {
		t.Fatalf("第二次退避 NextAttempt = %v want ~%v", st.NextAttempt, want30)
	}
}

func TestManagerRateLimited(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	ca.set429("3600")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	before := clock.Now()
	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)

	st := m.Status("127.0.0.1")
	if st.ErrorCode != ReasonRateLimited {
		t.Fatalf("ErrorCode = %q", st.ErrorCode)
	}
	want := before.Add(time.Hour)
	if st.NextAttempt.Sub(want).Abs() > time.Second {
		t.Fatalf("NextAttempt = %v want ~%v", st.NextAttempt, want)
	}
}

// CA 注册账户回 503 + 长 Retry-After 时，这一步立刻以 account_failed 结束、交给 Manager 退避，
// 不在 lego 里按 Retry-After 睡着重试（注册用的是 Run 的长 ctx，睡下去整个 Run 都停）。
func TestManagerAccountUnavailableFailsFast(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	ca.mu.Lock()
	ca.reject503Account = "3600"
	ca.mu.Unlock()
	clock := newFakeClock()
	m := newTestManager(t, ca, t.TempDir(), clock)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	start := time.Now()
	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)

	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("step 用了 %v，应在一次请求后就返回", elapsed)
	}
	if st := m.Status("127.0.0.1"); st.ErrorCode != ReasonAccountFailed {
		t.Fatalf("ErrorCode = %q", st.ErrorCode)
	}
}

func TestManagerProfileUnsupported(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, false, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	if m.Status("127.0.0.1").ErrorCode != ReasonProfileUnsupported {
		t.Fatalf("ErrorCode = %q", m.Status("127.0.0.1").ErrorCode)
	}
}

func TestManagerSkipsCorruptStoredCertificate(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m1 := newTestManager(t, ca, dir, clock)
	ctx := context.Background()
	m1.Want(wantIDs("127.0.0.1"))
	m1.step(ctx)

	bundlePath := filepath.Join(dir, "certs", "127.0.0.1", bundleFile)
	badDER, err := makeWrongSANCertPEM()
	if err != nil {
		t.Fatal(err)
	}
	// 留下盘上的私钥、换掉证书：一对不配对的 key 与 cert
	old, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, _ := pem.Decode(old)
	if keyBlock == nil || !strings.HasSuffix(keyBlock.Type, "PRIVATE KEY") {
		t.Fatalf("bundle 第一块应是私钥，得到 %v", keyBlock)
	}
	if err := os.WriteFile(bundlePath, append(pem.EncodeToMemory(keyBlock), badDER...), 0o600); err != nil {
		t.Fatal(err)
	}

	m2 := newTestManager(t, ca, dir, clock)
	if _, ok := m2.Certificate("127.0.0.1"); ok {
		t.Fatal("损坏证书不应加载")
	}
	m2.Want(wantIDs("127.0.0.1"))
	m2.step(ctx)
	if _, ok := m2.Certificate("127.0.0.1"); !ok {
		t.Fatal("应重新申请成功")
	}
}

// makeWrongSANCertPEM 生成与盘上私钥不配的 ECDSA 自签证书，SAN 为 127.0.0.1。
func makeWrongSANCertPEM() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "wrong"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

func TestManagerCollectsUnusedAfterSevenDays(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	certDir := filepath.Join(dir, "certs", "127.0.0.1")

	m.Want(nil)
	clock.Add(unusedKeep - time.Minute)
	runUntilIdle(t, m, ctx, clock)
	if _, err := os.Stat(certDir); err != nil {
		t.Fatalf("未满 7 天不应删目录: %v", err)
	}

	clock.Add(2 * time.Minute)
	runUntilIdle(t, m, ctx, clock)
	if _, err := os.Stat(certDir); !os.IsNotExist(err) {
		t.Fatalf("满 7 天应删目录: err=%v", err)
	}
	if _, ok := m.Certificate("127.0.0.1"); ok {
		t.Fatal("Certificate 应不存在")
	}
}

func TestManagerWantDoesNotResetBackoff(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	ca.managerHTTPPort = reservePort(t)

	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	if m.Status("127.0.0.1").ErrorCode != ReasonValidationFailed {
		t.Fatal("应先 validation_failed")
	}
	nextBefore := m.Status("127.0.0.1").NextAttempt
	ordersBefore, _, _ := ca.stats()

	m.Want(wantIDs("127.0.0.1"))
	if !m.Status("127.0.0.1").NextAttempt.Equal(nextBefore) {
		t.Fatal("Want 不应重置 NextAttempt")
	}
	m.step(ctx)
	ordersAfter, _, _ := ca.stats()
	if ordersAfter != ordersBefore {
		t.Fatalf("退避中 step 不应下新单: %d -> %d", ordersBefore, ordersAfter)
	}
}

func TestManagerPurge(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	if err := m.Purge(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "account.json")); !os.IsNotExist(err) {
		t.Fatalf("account.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "certs", "127.0.0.1")); !os.IsNotExist(err) {
		t.Fatalf("cert dir: %v", err)
	}
	if _, ok := m.Certificate("127.0.0.1"); ok {
		t.Fatal("Purge 后不应有证书")
	}

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	if _, ok := m.Certificate("127.0.0.1"); !ok {
		t.Fatal("Purge 后应能重新注册并申请")
	}
}

// step 选中闲置满期的证书、放锁后主循环又 Want 回来：doRecycle 复核后不删（certs 审查 S2）。
func TestManagerRecycleRechecksWanted(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	m.Want(nil)
	clock.Add(unusedKeep + time.Minute)
	m.mu.Lock()
	st := m.store
	m.mu.Unlock()
	// 相当于 step 已在锁内选中回收、放锁之后这一刻
	m.Want(wantIDs("127.0.0.1"))
	m.doRecycle("127.0.0.1", st)

	if _, ok := m.Certificate("127.0.0.1"); !ok {
		t.Fatal("又被需要的证书不应被回收")
	}
	if _, err := os.Stat(filepath.Join(dir, "certs", "127.0.0.1", bundleFile)); err != nil {
		t.Fatalf("又被需要的证书文件不应被删: %v", err)
	}
}

// 注册账户期间被 Purge（Tombstone）：账户不挂回去，account.json 不留（certs 审查 S3）。
func TestManagerPurgeDuringRegistrationDropsAccount(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	var once sync.Once
	ca.mu.Lock()
	ca.onNewAccount = func() { once.Do(func() { _ = m.Purge() }) }
	ca.mu.Unlock()
	ctx := context.Background()

	m.Want(wantIDs("127.0.0.1"))
	m.step(ctx)
	if _, err := os.Stat(filepath.Join(dir, "account.json")); !os.IsNotExist(err) {
		t.Fatalf("Purge 之后不应留下 account.json: %v", err)
	}
	m.mu.Lock()
	is := m.issuer
	m.mu.Unlock()
	if is != nil {
		t.Fatal("Purge 期间注册的账户不应挂回去")
	}
	if _, ok := m.Certificate("127.0.0.1"); ok {
		t.Fatal("Purge 之后不应有证书")
	}
}
