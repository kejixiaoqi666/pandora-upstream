package flesswire

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func relaySecurityFixture(t *testing.T) (RelaySecurity, RelaySecurity) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "public-relay-fixture-ca"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	leaf := func(serial int64, name string, usage x509.ExtKeyUsage) tls.Certificate {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{name}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		d, err := x509.CreateCertificate(rand.Reader, cert, ca, &k.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{d, der}, PrivateKey: k}
	}
	server := leaf(2, "owner.example.test", x509.ExtKeyUsageServerAuth)
	client := leaf(3, "entry.example.test", x509.ExtKeyUsageClientAuth)
	return RelaySecurity{Certificate: server, PeerCA: pool, PeerPins: [][32]byte{sha256.Sum256(client.Certificate[0])}},
		RelaySecurity{Certificate: client, PeerCA: pool, PeerPins: [][32]byte{sha256.Sum256(server.Certificate[0])}, ServerName: "owner.example.test"}
}

func TestOwnerRelayAuthenticatedMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	claims := fixtureDirectionClaims()
	var starts atomic.Int32
	sources := make(chan string, 1)
	owner, err := NewAsymmetricServer(ctx, AsymmetricServerOptions{Scope: claims.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
		Handle: func(_ context.Context, _ int64, conn net.Conn) {
			starts.Add(1)
			sources <- conn.RemoteAddr().String()
			if _, err := io.Copy(conn, conn); err == nil {
				_ = conn.(interface{ CloseWrite() error }).CloseWrite()
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	serverSecurity, clientSecurity := relaySecurityFixture(t)
	server, err := NewOwnerRelay(ctx, owner, serverSecurity)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var serving sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Add(1)
			go func() { defer serving.Done(); _ = server.ServeConn(ctx, conn, OwnerRelayHooks{}) }()
		}
	}()
	defer func() { _ = listener.Close(); <-acceptDone; _ = server.Close(); serving.Wait() }()
	entry, err := NewEntryRelay(ctx, EntryRelayOptions{Scope: claims.Scope, Security: clientSecurity,
		Dial: func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer entry.Close()
	observed := "192.0.2.10:23456"
	client, err := DialAsymmetric(ctx, ctx, AsymmetricClientOptions{Scope: claims.Scope, UserID: claims.UserID, Password: "public-direction-fixture",
		Dial: func(context.Context, byte) (net.Conn, error) {
			left, right := net.Pipe()
			go func() {
				_ = entry.Forward(ctx, &relaySourceConn{Conn: right, source: &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 23456}}, nil)
			}()
			return left, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if got := <-sources; got != observed {
		t.Fatalf("owner来源=%s", got)
	}
	for round := range 4 {
		if round > 0 {
			if err := client.MigrateDownlink(ctx); err != nil {
				t.Fatal(err)
			}
		}
		payload := bytes.Repeat([]byte("relay-public-fixture"), 10000)
		done := make(chan error, 1)
		go func() { _, err := client.Write(payload); done <- err }()
		got := make([]byte, len(payload))
		if _, err := io.ReadFull(client, got); err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("中继字节=%d，错误=%v", len(got), err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(client); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 1 {
		t.Fatalf("owner启动%d次", starts.Load())
	}
	_ = client.Close()
	_ = entry.Close()
	_ = server.Close()
	entry.mu.Lock()
	entries := len(entry.active)
	entry.mu.Unlock()
	server.mu.Lock()
	owned := len(server.active)
	server.mu.Unlock()
	if entries != 0 || owned != 0 {
		t.Fatalf("中继残留=%d/%d", entries, owned)
	}
}
