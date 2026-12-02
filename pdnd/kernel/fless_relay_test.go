package kernel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

func flessRelayPKI(t *testing.T, address string) (map[string]any, map[string]any) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageCertSign}
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root}), 0600); err != nil {
		t.Fatal(err)
	}
	makeLeaf := func(name string, serial int64, usage x509.ExtKeyUsage) (map[string]any, string) {
		private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{name + ".example.test"},
			NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &private.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := x509.MarshalPKCS8PrivateKey(private)
		if err != nil {
			t.Fatal(err)
		}
		certPath, keyPath := filepath.Join(dir, name+".pem"), filepath.Join(dir, name+"-key.pem")
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(der)
		return map[string]any{"role": name, "address": address, "cert_path": certPath, "key_path": keyPath, "ca_path": caPath}, hex.EncodeToString(hash[:])
	}
	owner, ownerPin := makeLeaf("owner", 2, x509.ExtKeyUsageServerAuth)
	entry, entryPin := makeLeaf("entry", 3, x509.ExtKeyUsageClientAuth)
	owner["peer_pins"], entry["peer_pins"] = []string{entryPin}, []string{ownerPin}
	entry["server_name"] = "owner.example.test"
	return owner, entry
}

func attachFlessRelayEntry(t *testing.T, ctx context.Context, spec InboundSpec, endpoint flessListener, entryConfig map[string]any) {
	t.Helper()
	// owner由正常启动流程装配，本函数只启动另一个不拥有用户表/业务出口的入口。
	entrySpec := spec
	entrySpec.Config.Raw = make(map[string]any)
	for k, v := range spec.Config.Raw {
		entrySpec.Config.Raw[k] = v
	}
	entrySpec.Config.Raw["relay"], entrySpec.Config.Raw["carrier"] = entryConfig, endpoint.carrier
	value, err := newFlessAdapter(entrySpec)
	if err != nil {
		t.Fatal(err)
	}
	entry := value.(*flessAdapter)
	if err := entry.startListeners(ctx, entrySpec, AdapterHooks{DataPlane: flessRejectPlane{t}}, []flessListener{endpoint}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = entry.Close() })
	if entry.asymmetric != nil {
		t.Fatal("转交入口不应拥有第二个逻辑owner")
	}
}

func reserveTCPPortText(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	return port
}

type flessRejectPlane struct{ t *testing.T }

func (p flessRejectPlane) DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error) {
	p.t.Error("转交入口不能拨业务目标")
	return nil, net.ErrClosed
}
func (p flessRejectPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	p.t.Error("转交入口不能建业务UDP")
	return nil, net.ErrClosed
}
