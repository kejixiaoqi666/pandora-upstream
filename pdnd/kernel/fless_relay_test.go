package kernel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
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
	entry.relayDialer.ControlContext = nil // 测试里的 owner 在回环地址上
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

// 面板下发的内部链地址指向本机或内网时，入口不建连：对端监听上一个连接都收不到。
// 对照组去掉拨号检查，同样的配置能连到，证明测试本身看得见建连。
func TestFlessRelayEntryDialsOnlyPublicOwner(t *testing.T) {
	for _, allowLocal := range []bool{false, true} {
		owner, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close()
		accepted := make(chan struct{}, 1)
		go func() {
			if conn, err := owner.Accept(); err == nil {
				accepted <- struct{}{}
				_ = conn.Close()
			}
		}()
		_, entryConfig := flessRelayPKI(t, owner.Addr().String())
		spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Port: 443, Raw: map[string]any{"topology": "asymmetric", "scope": strings.Repeat("01", 16), "relay": entryConfig}}}
		cfg, err := parseFlessRelay(spec)
		if err != nil {
			t.Fatal(err)
		}
		value, err := newFlessAdapter(spec)
		if err != nil {
			t.Fatal(err)
		}
		entry := value.(*flessAdapter)
		if allowLocal {
			entry.relayDialer.ControlContext = nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := entry.setupFlessRelay(ctx, [16]byte{1}, cfg); err != nil {
			t.Fatal(err)
		}
		source, peer := net.Pipe()
		defer peer.Close()
		if entry.entryRelay.Forward(ctx, source, nil) == nil {
			t.Fatal("对端立即关闭，转交不应成功")
		}
		select {
		case <-accepted:
			if !allowLocal {
				t.Fatal("内部链入口连到了回环地址")
			}
		case <-time.After(300 * time.Millisecond):
			if allowLocal {
				t.Fatal("对照组没有建连，测试看不见拨号")
			}
		}
	}
}

// 内部链入口看不到票据：owner 回出准入应答（{1,0}）时归还认证前名额，同源洪泛挤不掉已在收发数据的转交会话；
// owner 拒绝（{1,1}）的连接仍占着名额，照样被挤掉（对照组，证明洪泛真能踢人）。
func TestFlessRelayEntryKeepsAdmittedSessionUnderFlood(t *testing.T) {
	for _, status := range []byte{0, 1} {
		ownerConfig, entryConfig := flessRelayPKI(t, "")
		cert, err := tls.LoadX509KeyPair(ownerConfig["cert_path"].(string), ownerConfig["key_path"].(string))
		if err != nil {
			t.Fatal(err)
		}
		owner, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
			NextProtos: []string{"pandora-fless-owner/1"}, ClientAuth: tls.RequireAnyClientCert})
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Close()
		go func() {
			for {
				conn, err := owner.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					// 内部前言 44 字节，方向请求是票据 114 字节加偏移 8 字节
					if _, err := io.ReadFull(conn, make([]byte, 44+114+8)); err != nil {
						return
					}
					if _, err := conn.Write([]byte{1, status}); err != nil {
						return
					}
					_, _ = io.Copy(conn, conn)
				}()
			}
		}()
		entryConfig["address"] = owner.Addr().String()
		raw, _, _ := anyTLSRealityRaw(t, "127.0.0.1:9")
		raw["wire_version"], raw["carrier"], raw["topology"], raw["scope"], raw["relay"] = 1, "direct", "asymmetric", strings.Repeat("01", 16), entryConfig
		spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		value, err := newFlessAdapter(spec)
		if err != nil {
			t.Fatal(err)
		}
		entry := value.(*flessAdapter)
		entry.relayDialer.ControlContext = nil // 测试里的 owner 在回环地址上
		if err := entry.startListeners(t.Context(), spec, AdapterHooks{DataPlane: flessRejectPlane{t}}, []flessListener{{listener: listener, carrier: "direct"}}); err != nil {
			t.Fatal(err)
		}
		defer entry.Close()
		dial := func() net.Conn {
			t.Helper()
			d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}, Timeout: time.Second}
			conn, err := d.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			return conn
		}
		roundTrip := func(conn net.Conn, payload string) error {
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err := conn.Write([]byte(payload)); err != nil {
				return err
			}
			got := make([]byte, len(payload))
			_, err := io.ReadFull(conn, got)
			return err
		}
		victim := dial()
		if _, err := victim.Write(make([]byte, 114+8)); err != nil {
			t.Fatal(err)
		}
		_ = victim.SetReadDeadline(time.Now().Add(2 * time.Second))
		var response [2]byte
		if _, err := io.ReadFull(victim, response[:]); err != nil || response != [2]byte{1, status} {
			t.Fatalf("状态 %d：没收到 owner 的应答 %v：%v", status, response, err)
		}
		if err := roundTrip(victim, "before"); err != nil {
			t.Fatalf("状态 %d：洪泛前往返失败：%v", status, err)
		}
		for range flessPreauthPerSource {
			dial()
		}
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			entry.preauth.mu.Lock()
			held := entry.preauth.all.Len()
			entry.preauth.mu.Unlock()
			if held == flessPreauthPerSource {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("状态 %d：洪泛后名额 %d，等不到 %d", status, held, flessPreauthPerSource)
			}
		}
		err = roundTrip(victim, "after")
		if status == 0 && err != nil {
			t.Fatalf("已准入的转交会话被同源洪泛挤掉：%v", err)
		}
		if status == 1 && err == nil {
			t.Fatal("对照组：被拒的连接没被洪泛挤掉，测试看不见踢人")
		}
	}
}
