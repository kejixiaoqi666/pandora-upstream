package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/test/bufconn"
)

type hopHelloControl struct {
	nodev1.UnimplementedControlServiceServer
	hello chan *nodev1.Hello
}

func (c *hopHelloControl) Session(stream grpc.BidiStreamingServer[nodev1.SessionRequest, nodev1.SessionResponse]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	select {
	case c.hello <- req.GetHello():
	case <-stream.Context().Done():
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

// 真 mTLS + protobuf 流验证生产 sessionFeatures：主面板有升级器，额外面板没有。
func TestHy2HopMainAndExtraPanelHello(t *testing.T) {
	for _, primary := range []bool{true, false} {
		name := "extra"
		if primary {
			name = "main"
		}
		t.Run(name, func(t *testing.T) {
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
			der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			ca, err = x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			uri, err := url.Parse("spiffe://pandora/server/" + idMain)
			if err != nil {
				t.Fatal(err)
			}
			leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}, DNSNames: []string{"panel.example.test"}, URIs: []*url.URL{uri}}
			leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			keyDER, err := x509.MarshalECPrivateKey(key)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			writePanelTestFile(t, filepath.Join(dir, "ca.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})))
			writePanelTestFile(t, filepath.Join(dir, "cert.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})))
			writePanelTestFile(t, filepath.Join(dir, "key.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})))
			writePanelTestFile(t, filepath.Join(dir, "server_id"), idMain)
			identity, err := panel.LoadIdentity(dir)
			if err != nil {
				t.Fatal(err)
			}
			pool := x509.NewCertPool()
			pool.AddCert(ca)
			lis := bufconn.Listen(1 << 20)
			server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool})))
			control := &hopHelloControl{hello: make(chan *nodev1.Hello, 1)}
			nodev1.RegisterControlServiceServer(server, control)
			go func() { _ = server.Serve(lis) }()
			defer server.Stop()
			var up node.Upgrader
			if primary {
				up = newUpgrader(nil, upgradeEnv{serial: 100, keyring: testKeyring(t), exe: upgrade.DefaultBinPath}, "abc", nil, slog.New(slog.DiscardHandler))
			}
			session, err := panel.NewSession(panel.SessionOptions{Address: "panel.example.test:9443", Identity: identity, Features: sessionFeatures(up), Applied: func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil }, Dialer: func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }, Logger: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); _ = session.Run(ctx) }()
			defer func() { cancel(); <-done }()
			select {
			case hello := <-control.hello:
				if hello == nil || !slices.Contains(hello.GetFeatures(), panel.FeatureHy2Hop) {
					t.Fatal("实发 Hello 缺 hy2_hop")
				}
				if slices.Contains(hello.GetFeatures(), panel.FeatureUpgrade) != primary {
					t.Fatal("升级能力应只在主面板声明")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("未收到真实 Hello")
			}
		})
	}
}
