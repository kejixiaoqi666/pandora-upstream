package kernel

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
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

// 换了证书文件：到了检查间隔新握手用新证书；只换了一半（私钥不配对）保留旧证书；没到间隔不查文件。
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
	get, err := inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeCertFiles(t, certPath, keyPath, c2, -30*time.Minute)
	if got := serialOf(t, get); got != 1 {
		t.Fatalf("没到检查间隔应仍是第一张，得到 %d", got)
	}

	// 间隔为 0：每次握手都查，文件变了就换上。
	certReloadEvery = 0
	get, err = inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, nil)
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

	// 文件被删（正在替换）：保留旧证书。
	_ = os.Remove(certPath)
	if got := serialOf(t, get); got != 3 {
		t.Fatalf("文件暂时不在时应保留旧证书，得到 %d", got)
	}

	// 补齐后恢复加载。
	writeCertFiles(t, certPath, keyPath, c1, 0)
	if got := serialOf(t, get); got != 1 {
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
	get, err := inboundCertificate(map[string]any{"cert_path": certPath, "key_path": keyPath}, nil)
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
