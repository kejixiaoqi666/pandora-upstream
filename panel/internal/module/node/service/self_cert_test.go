package service

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewSelfCertFingerprintMatchesDER(t *testing.T) {
	now := time.Now()
	certPEM, keyDER, fp, notAfter, err := newSelfCert("node1.example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		t.Fatal("证书 PEM 解不开")
	}
	sum := sha256.Sum256(block.Bytes)
	if hex.EncodeToString(sum[:]) != fp {
		t.Fatalf("指纹与证书 DER 不符: %s", fp)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.DNSNames[0] != "node1.example.com" {
		t.Fatalf("证书名字不对: %v %v", err, cert)
	}
	if notAfter.Sub(now) < 9*365*24*time.Hour {
		t.Fatalf("有效期太短: %v", notAfter)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if _, err := tls.X509KeyPair([]byte(certPEM), keyPEM); err != nil {
		t.Fatalf("证书与私钥配不上: %v", err)
	}
	if c2, _, fp2, _, _ := newSelfCert("node1.example.com", now); c2 == certPEM || fp2 == fp {
		t.Fatal("两次生成应该不同")
	}
}

func TestBuildNodeConfigDocSelfCertInline(t *testing.T) {
	proto := `{"cert_mode":"self"}`
	self := &selfCertDoc{CertPEM: "CERT", KeyPEM: "KEY"}
	doc, err := buildNodeConfigDoc(uuid.New(), "hysteria2", 443, "node.example.com", proto, nil, nil, nil, self)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(doc.JSON, &m); err != nil {
		t.Fatal(err)
	}
	if m["cert_mode"] != "self" || m["cert_pem"] != "CERT" || m["key_pem"] != "KEY" {
		t.Fatalf("自签证书没内联: %v", m)
	}
	if _, has := m["cert_path"]; has {
		t.Fatalf("自签不该带路径: %v", m)
	}
	if _, err := buildNodeConfigDoc(uuid.New(), "hysteria2", 443, "node.example.com", proto, nil, nil, nil, nil); err == nil {
		t.Fatal("没有自签证书应报错（该节点被跳过）")
	}
}
