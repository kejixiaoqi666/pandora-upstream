package kernel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// writeCertFiles 把一张测试证书写成 PEM 文件对；修改时间往后拨 offset，保证与上一版不同。
func writeCertFiles(t *testing.T, certPath, keyPath string, cert *tls.Certificate, offset time.Duration) {
	t.Helper()
	keyDER, err := x509.MarshalECPrivateKey(cert.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(offset)
	_ = os.Chtimes(certPath, stamp, stamp)
	_ = os.Chtimes(keyPath, stamp, stamp)
}

func serialOf(t *testing.T, get func(*tls.ClientHelloInfo) (*tls.Certificate, error)) int64 {
	t.Helper()
	cert, err := get(nil)
	if err != nil || cert == nil {
		t.Fatalf("取证书失败: %v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.SerialNumber.Int64()
}

// 换了证书文件：到了检查间隔新握手用新证书；只换了一半（私钥不配对）保留旧证书，另一半补上就换；没到间隔不查文件。
func TestFileCertificateReload(t *testing.T) {
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	c1, _ := testCertFor(t, 1, "node.example.test")
	c2, _ := testCertFor(t, 2, "node.example.test")
	c3, _ := testCertFor(t, 3, "node.example.test")
	writeCertFiles(t, certPath, keyPath, c1, -time.Hour)

	// 间隔很长：换了文件也不查，照旧给第一张。
	certReloadEvery = time.Hour
	get, err := inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, AdapterHooks{})
	if err != nil {
		t.Fatal(err)
	}
	writeCertFiles(t, certPath, keyPath, c2, -30*time.Minute)
	if got := serialOf(t, get); got != 1 {
		t.Fatalf("没到检查间隔应仍是第一张，得到 %d", got)
	}

	// 间隔为 0：每次握手都查，文件变了就换上。
	certReloadEvery = 0
	get, err = inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, AdapterHooks{})
	if err != nil {
		t.Fatal(err)
	}
	if got := serialOf(t, get); got != 2 {
		t.Fatalf("启动时应加载当前文件（第二张），得到 %d", got)
	}
	writeCertFiles(t, certPath, keyPath, c3, -10*time.Minute)
	if got := serialOf(t, get); got != 3 {
		t.Fatalf("文件变了应换成第三张，得到 %d", got)
	}

	// 只换了证书、私钥还是旧的：加载失败，保留第三张继续服务。
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c1.Certificate[0]}), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serialOf(t, get); got != 3 {
		t.Fatalf("证书与私钥不配对时应保留旧证书，得到 %d", got)
	}

	// 再只换私钥、和上一步的证书配成一对（certbot hook 就是先 mv fullchain、再 mv privkey）：换上。
	keyDER, err := x509.MarshalECPrivateKey(c1.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serialOf(t, get); got != 1 {
		t.Fatalf("私钥补上、配成一对后应换成第一张，得到 %d", got)
	}

	// 文件被删（正在替换）：保留旧证书。
	_ = os.Remove(certPath)
	if got := serialOf(t, get); got != 1 {
		t.Fatalf("文件暂时不在时应保留旧证书，得到 %d", got)
	}

	// 补齐后恢复加载。
	writeCertFiles(t, certPath, keyPath, c2, 0)
	if got := serialOf(t, get); got != 2 {
		t.Fatalf("文件补齐后应换成新的一张，得到 %d", got)
	}
}

// 并发握手时换文件：每次都拿到一张完整可用的证书（不是 nil、不是半截），换完以后最终用上新的那张。带 -race 跑。
func TestFileCertificateReloadConcurrent(t *testing.T) {
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	certReloadEvery = 0
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	c1, _ := testCertFor(t, 1, "node.example.test")
	c2, _ := testCertFor(t, 2, "node.example.test")
	writeCertFiles(t, certPath, keyPath, c1, -time.Hour)
	get, err := inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, AdapterHooks{})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				cert, err := get(nil)
				if err != nil || cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
					errs <- fmt.Errorf("拿到不完整的证书：%v", err)
					return
				}
				leaf, err := x509.ParseCertificate(cert.Certificate[0])
				if err != nil || (leaf.SerialNumber.Int64() != 1 && leaf.SerialNumber.Int64() != 2) {
					errs <- fmt.Errorf("拿到意外的证书：%v", err)
					return
				}
			}
		}()
	}
	writeCertFiles(t, certPath, keyPath, c2, 0)
	deadline := time.Now().Add(5 * time.Second)
	for serialOf(t, get) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("换了文件 5 秒后仍没用上新证书")
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// testCertNotAfter 造一张到 notAfter 过期的自签测试证书。
func testCertNotAfter(t *testing.T, serial int64, notAfter time.Time) *tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "pandora-test"},
		DNSNames:     []string{"node.example.test"},
		NotBefore:    notAfter.Add(-48 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

// logCapture 收下 fileCert 记的日志，用来断言告警去重与字段。
type logCapture struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (l *logCapture) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logCapture) WithGroup(string) slog.Handler            { return l }
func (l *logCapture) Handle(_ context.Context, r slog.Record) error {
	line := r.Level.String() + " " + r.Message
	r.Attrs(func(a slog.Attr) bool {
		line += " " + a.Key + "=" + a.Value.String()
		return true
	})
	l.mu.Lock()
	l.msgs = append(l.msgs, line)
	l.mu.Unlock()
	return nil
}

func (l *logCapture) warns() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, m := range l.msgs {
		if strings.HasPrefix(m, "WARN ") {
			out = append(out, m)
		}
	}
	return out
}

// 回归：新的一对写好了、私钥暂时不可读（权限没改好），管理员随后 chmod 修好。chmod 只改 ctime，修改时间与大小都不变，
// 加载失败时若把这版文件记成「已看过」，内核就永远用旧证书，而心跳每拍重读成功、报新证书的到期时间。
// 失败的这版下一轮要再试，修好后换上；告警同一版只记一次，带证书路径。
func TestFileCertificateRetriesAfterLoadFailure(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 无视权限位")
	}
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	certReloadEvery = 0
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	c1, _ := testCertFor(t, 1, "node.example.test")
	c2, _ := testCertFor(t, 2, "node.example.test")
	writeCertFiles(t, certPath, keyPath, c1, -time.Hour)
	fc, err := loadFileCert(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logCapture{}
	fc.log = slog.New(logs)

	writeCertFiles(t, certPath, keyPath, c2, -30*time.Minute)
	if err := os.Chmod(keyPath, 0); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := serialOf(t, fc.get); got != 1 {
			t.Fatalf("私钥不可读时应保留第一张，得到 %d", got)
		}
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serialOf(t, fc.get); got != 2 {
		t.Fatalf("权限修好后应换成第二张，得到 %d", got)
	}
	if w := logs.warns(); len(w) != 1 || !strings.Contains(w[0], "加载失败") || !strings.Contains(w[0], "cert_path="+certPath) {
		t.Fatalf("同一版文件加载失败应只记一条带 cert_path 的告警，得到 %q", w)
	}
}

// 新的一对已过期、当前证书还有效：保留当前的（告警一次，带路径）；当前的也过期了才换上。
func TestFileCertificateKeepsValidOverExpired(t *testing.T) {
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	certReloadEvery = 0
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	now := time.Now()
	valid := testCertNotAfter(t, 1, now.Add(24*time.Hour))
	expired := testCertNotAfter(t, 2, now.Add(-time.Hour))
	writeCertFiles(t, certPath, keyPath, valid, -time.Hour)
	fc, err := loadFileCert(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logCapture{}
	fc.log = slog.New(logs)

	writeCertFiles(t, certPath, keyPath, expired, -30*time.Minute)
	for range 3 {
		if got := serialOf(t, fc.get); got != 1 {
			t.Fatalf("新的已过期、旧的还有效时应保留旧的，得到 %d", got)
		}
	}
	if w := logs.warns(); len(w) != 1 || !strings.Contains(w[0], "已过期") || !strings.Contains(w[0], "cert_path="+certPath) {
		t.Fatalf("应只记一条带 cert_path 的过期告警，得到 %q", w)
	}

	// 当前的也过期了（拨快时钟）：换上文件里的那张，总比两张都过期却不跟文件走好。
	fc.reload(now.Add(48 * time.Hour))
	if got := serialOf(t, fc.get); got != 2 {
		t.Fatalf("当前证书也过期后应换成文件里的那张，得到 %d", got)
	}
}

// 真实 TLS 握手：换了证书文件后新连接拿到新证书，换之前建立的连接照常收发、证书不变。
func TestFileCertificateReloadOverTLS(t *testing.T) {
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	certReloadEvery = 0
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	c1, _ := testCertFor(t, 1, "node.example.test")
	c2, _ := testCertFor(t, 2, "node.example.test")
	writeCertFiles(t, certPath, keyPath, c1, -time.Hour)
	get, err := inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, AdapterHooks{})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: get})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	dial := func() (*tls.Conn, int64) {
		t.Helper()
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true, ServerName: "node.example.test"}) //nolint:gosec // 测试只看对端给的是哪张证书
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		return conn, conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
	}
	echo := func(conn *tls.Conn, msg string) {
		t.Helper()
		if _, err := conn.Write([]byte(msg)); err != nil {
			t.Fatalf("写 %q：%v", msg, err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != msg {
			t.Fatalf("回显 %q 得到 %q：%v", msg, buf, err)
		}
	}

	held, serial := dial()
	if serial != 1 {
		t.Fatalf("换之前应拿到第一张，得到 %d", serial)
	}
	echo(held, "before")

	writeCertFiles(t, certPath, keyPath, c2, 0)
	fresh, serial := dial()
	if serial != 2 {
		t.Fatalf("换了文件后新连接应拿到第二张，得到 %d", serial)
	}
	echo(fresh, "fresh")
	echo(held, "after")
	if got := held.ConnectionState().PeerCertificates[0].SerialNumber.Int64(); got != 1 {
		t.Fatalf("已建立的连接证书不应变，得到 %d", got)
	}
}

// 回归：心跳读的 InboundCertNotAfter 与握手给出的证书始终是同一张，空闲入站（没有握手）也按间隔查文件。
// 审查的时间线：A（10 天）在服务 → 放上有效的 B、没到检查点 → 又换成过期的 E → 检查点：E 过期、A 有效，保留 A →
// 11 天后 A 也过期，换上文件里的 E（当前的也过期了才换）。每一步先问到期（不握手），再握手核对是同一张。
func TestFileCertKernelTimeline(t *testing.T) {
	oldEvery, oldNow := certReloadEvery, certNow
	t.Cleanup(func() { certReloadEvery, certNow = oldEvery, oldNow })
	var mu sync.Mutex
	clock := time.Now()
	certNow = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }
	certReloadEvery = time.Minute

	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	start := certNow()
	a := testCertNotAfter(t, 1, start.Add(10*24*time.Hour))
	b := testCertNotAfter(t, 2, start.Add(90*24*time.Hour))
	e := testCertNotAfter(t, 3, start.Add(-time.Hour))
	writeCertFiles(t, certPath, keyPath, a, -3*time.Hour)

	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	const tag = "cert-timeline"
	port := reserveTCPPort(t)
	cfg := &core.InboundConfig{Tag: tag, Protocol: "trojan", Listen: "127.0.0.1", Port: port,
		Raw: map[string]any{"tls": true, "cert_path": certPath, "key_path": keyPath}}
	if err := c.ApplyInbound(cfg, nil); err != nil {
		t.Fatal(err)
	}
	served := func() int64 {
		t.Helper()
		conn, err := tls.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // 只看对端给的是哪张
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
	}
	step := func(name string, want *tls.Certificate, serial int64) {
		t.Helper()
		got, ok := c.InboundCertNotAfter(tag)
		if !ok || !got.Equal(want.Leaf.NotAfter) {
			t.Fatalf("%s：InboundCertNotAfter = %v %v，期望 %v", name, got, ok, want.Leaf.NotAfter)
		}
		if s := served(); s != serial {
			t.Fatalf("%s：握手拿到第 %d 张，期望第 %d 张（心跳与握手不是同一张）", name, s, serial)
		}
	}
	for _, x := range []*tls.Certificate{a, b, e} {
		leaf, err := x509.ParseCertificate(x.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		x.Leaf = leaf
	}

	step("A 在服务", a, 1)
	writeCertFiles(t, certPath, keyPath, b, -2*time.Hour)
	writeCertFiles(t, certPath, keyPath, e, -time.Hour)
	step("没到检查点，B、E 先后放上", a, 1)
	advance(2 * time.Minute)
	step("检查点：E 已过期、A 还有效", a, 1)
	advance(11 * 24 * time.Hour)
	step("A 也过期了，换上 E", e, 3)

	// 空闲入站：只问到期、不握手，到了检查点也换上新文件
	writeCertFiles(t, certPath, keyPath, b, 0)
	advance(2 * time.Minute)
	if got, ok := c.InboundCertNotAfter(tag); !ok || !got.Equal(b.Leaf.NotAfter) {
		t.Fatalf("空闲入站：InboundCertNotAfter = %v %v，期望 B %v", got, ok, b.Leaf.NotAfter)
	}
	if s := served(); s != 2 {
		t.Fatalf("空闲入站换上 B 后握手拿到第 %d 张", s)
	}

	if err := c.DelInbound(tag); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.InboundCertNotAfter(tag); ok {
		t.Fatal("入站删掉后不应再报证书到期")
	}
}

// GODEBUG=x509keypairleaf=0 时标准库不填 Leaf：加载要自己解析，查到期与比较新旧证书不能空指针。
func TestFileCertLeafWithoutStdlibLeaf(t *testing.T) {
	t.Setenv("GODEBUG", "x509keypairleaf=0")
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	valid := testCertNotAfter(t, 1, time.Now().Add(24*time.Hour))
	writeCertFiles(t, certPath, keyPath, valid, -time.Hour)
	if pair, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil || pair.Leaf != nil {
		t.Skipf("这个 Go 版本的 GODEBUG 不再关 Leaf（err=%v）", err)
	}
	old := certReloadEvery
	t.Cleanup(func() { certReloadEvery = old })
	certReloadEvery = 0
	fc, err := loadFileCert(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	want := valid.Certificate[0]
	leaf, _ := x509.ParseCertificate(want)
	if got := fc.NotAfter(); !got.Equal(leaf.NotAfter) {
		t.Fatalf("到期 %v，期望 %v", got, leaf.NotAfter)
	}
	writeCertFiles(t, certPath, keyPath, testCertNotAfter(t, 2, time.Now().Add(48*time.Hour)), 0)
	if got := serialOf(t, fc.get); got != 2 {
		t.Fatalf("换文件后应换成第二张，得到 %d", got)
	}
}

// 新配置起不来（新端口被占）、回滚恢复旧入站之后，恢复出来的那一代也要登记证书：不然心跳问不到到期，过期也不报 cert_expired。
func TestRollbackKeepsCertRegistered(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	a := testCertNotAfter(t, 1, time.Now().Add(10*24*time.Hour))
	writeCertFiles(t, certPath, keyPath, a, -time.Hour)
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	const tag = "cert-rollback"
	raw := map[string]any{"tls": true, "cert_path": certPath, "key_path": keyPath}
	if err := c.ApplyInbound(&core.InboundConfig{Tag: tag, Protocol: "trojan", Listen: "127.0.0.1", Port: reserveTCPPort(t), Raw: raw}, nil); err != nil {
		t.Fatal(err)
	}
	before, ok := c.InboundCertNotAfter(tag)
	if !ok {
		t.Fatal("装上后应问得到证书到期")
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0") // 新端口被别的进程占着：Start 时 bind 失败，走 restoreInbound
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	bad := &core.InboundConfig{Tag: tag, Protocol: "trojan", Listen: "127.0.0.1", Port: occupied.Addr().(*net.TCPAddr).Port, Raw: raw}
	var applyErr *core.ConfigApplyError
	if err := c.ApplyInbound(bad, nil); !errors.As(err, &applyErr) || !applyErr.PreviousPreserved {
		t.Fatalf("新端口被占应失败并恢复旧入站，得到 %v", err)
	}
	if after, ok := c.InboundCertNotAfter(tag); !ok || !after.Equal(before) {
		t.Fatalf("回滚恢复的旧入站问不到证书到期：%v %v，期望 %v", after, ok, before)
	}
}
