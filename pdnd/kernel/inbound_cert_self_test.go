package kernel

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func selfPEMPair(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "x"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
}

func TestInboundCertificateSelf(t *testing.T) {
	c, k := selfPEMPair(t)
	raw := map[string]any{"cert_mode": "self", "cert_pem": c, "key_pem": k}
	if !inboundHasCertificate(raw) {
		t.Fatal("self 应算有证书")
	}
	get, err := inboundCertificate(raw, AdapterHooks{})
	if err != nil {
		t.Fatal(err)
	}
	if cert, err := get(nil); err != nil || cert == nil {
		t.Fatalf("取证书失败: %v", err)
	}
	if _, err := inboundCertificate(map[string]any{"cert_mode": "self"}, AdapterHooks{}); err == nil {
		t.Fatal("缺 PEM 应报错")
	}
	if _, err := inboundCertificate(map[string]any{"cert_mode": "self", "cert_pem": c, "key_pem": k, "cert_path": "/x"}, AdapterHooks{}); err == nil {
		t.Fatal("self 带路径应报错")
	}
}
