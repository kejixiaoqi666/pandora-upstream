package outbound

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func selfSignedCert(t *testing.T, cn string) (tls.Certificate, [32]byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{cn},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, sha256.Sum256(der)
}

// TestHy3ConfigPinVerifiesResumedSession verifies that TLS session resumption
// cannot bypass certificate_sha256 pinning (CWE-295 / gosec G123).
func TestHy3ConfigPinVerifiesResumedSession(t *testing.T) {
	certA, sumA := selfSignedCert(t, "pin-a.example.test")
	certB, _ := selfSignedCert(t, "pin-b.example.test")

	var useB atomic.Bool
	srvCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			if useB.Load() {
				return &certB, nil
			}
			return &certA, nil
		},
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tc := conn.(*tls.Conn)
				if err := tc.Handshake(); err == nil {
					_, _ = tc.Write([]byte("OK"))
					var b [1]byte
					_, _ = tc.Read(b[:])
				}
			}(c)
		}
	}()

	_, opts, err := hy3Settings(map[string]any{
		"server":             "127.0.0.1",
		"server_port":        443,
		"password":           "pw",
		"certificate_sha256": hex.EncodeToString(sumA[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	opts.TLS.ClientSessionCache = tls.NewLRUClientSessionCache(8)

	// Connection 1 with pinned certA: read server greeting so TLS 1.3 NewSessionTicket is delivered
	c1, err := tls.Dial("tcp", ln.Addr().String(), opts.TLS.Clone())
	if err != nil {
		t.Fatalf("first handshake with certA failed: %v", err)
	}
	var buf [2]byte
	if _, err := c1.Read(buf[:]); err != nil {
		t.Fatalf("read on conn1 failed: %v", err)
	}
	_ = c1.Close()

	// Switch server cert to unpinned certB, then resume session using ticket from certA
	useB.Store(true)
	c2, err := tls.Dial("tcp", ln.Addr().String(), opts.TLS.Clone())
	if err == nil {
		cs := c2.ConnectionState()
		_ = c2.Close()
		t.Fatalf("resumed TLS session accepted wrong certificate B (DidResume=%v)!", cs.DidResume)
	}
}
