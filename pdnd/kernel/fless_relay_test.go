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
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/flesswire"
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
	entry.relayDial = (&net.Dialer{}).DialContext // 测试里的 owner 在回环地址上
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
			entry.relayDial = (&net.Dialer{}).DialContext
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
		entry.relayDial = (&net.Dialer{}).DialContext // 测试里的 owner 在回环地址上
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
		if status == 1 {
			// 对照组：被拒的连接还在名册里。名册数到 64 时可能是它加 63 条洪泛，第 64 条还没登记、它还没被踢，
			// 所以这里等到它被踢（往返失败）为止，不按名册数判。
			for deadline := time.Now().Add(3 * time.Second); roundTrip(victim, "after") == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("对照组：被拒的连接没被洪泛挤掉，测试看不见踢人")
				}
			}
			continue
		}
		// 已准入的不在名册里：名册数到 64 就是 64 条洪泛全部登记完。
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
		if err := roundTrip(victim, "after"); err != nil {
			t.Fatalf("已准入的转交会话被同源洪泛挤掉：%v", err)
		}
	}
}

// owner 端口要公网可达：mTLS 握完之前按来源占名额（同源满了踢最老的），握完才计入 OwnerRelay 的 512。
// 原来 512 把握手中的也算进去、拒新：一个来源开 512 条空连接，所有入口都拨不进 owner。
func TestFlessOwnerRelayHandshakeSlotsPerSource(t *testing.T) {
	ownerConfig, entryConfig := flessRelayPKI(t, net.JoinHostPort("127.0.0.1", reserveTCPPortText(t)))
	raw, _, _ := anyTLSRealityRaw(t, "127.0.0.1:9")
	raw["wire_version"], raw["carrier"], raw["topology"], raw["scope"], raw["relay"] = 1, "direct", "asymmetric", strings.Repeat("01", 16), ownerConfig
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	value, err := newFlessAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	owner := value.(*flessAdapter)
	if err := owner.startListeners(t.Context(), spec, AdapterHooks{DataPlane: flessRejectPlane{t}}, []flessListener{{listener: listener, carrier: "direct"}}); err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	address := ownerConfig["address"].(string)
	dial := func(source string) net.Conn {
		t.Helper()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(source)}, Timeout: time.Second}
		conn, err := d.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	waitHeld := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			owner.ownerPreauth.mu.Lock()
			held := owner.ownerPreauth.all.Len()
			owner.ownerPreauth.mu.Unlock()
			if held == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("握手阶段名额 %d，等不到 %d", held, want)
			}
		}
	}
	// 同一来源超出同源名额：最老的一条被关。
	first := dial("127.0.0.2")
	for range flessOwnerPreauthPerSource {
		dial("127.0.0.2")
	}
	waitHeld(flessOwnerPreauthPerSource)
	_ = first.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := first.Read(make([]byte, 1)); err == nil || isTimeoutErr(err) {
		t.Fatalf("同源超出名额时最老的一条没被关：%v", err)
	}
	// 4 个来源合计 1024 条握手中的连接（全局占满，也超过 512），入口照样握得完 mTLS（踢掉最老的）。
	for source := range flessPreauthMax/flessOwnerPreauthPerSource - 1 {
		for range flessOwnerPreauthPerSource {
			dial(fmt.Sprintf("127.0.2.%d", source+1))
		}
	}
	waitHeld(flessPreauthMax)
	cert, err := tls.LoadX509KeyPair(entryConfig["cert_path"].(string), entryConfig["key_path"].(string))
	if err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(entryConfig["ca_path"].(string))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	entry := tls.Client(dial("127.0.0.3"), &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		RootCAs: roots, ServerName: "owner.example.test", NextProtos: []string{"pandora-fless-owner/1"}})
	_ = entry.SetDeadline(time.Now().Add(3 * time.Second))
	if err := entry.Handshake(); err != nil {
		t.Fatalf("握手中的空连接超过 512 时入口握不了 mTLS：%v", err)
	}
	// 握完后 owner 在等内部前言：连接还开着，不是被关掉。
	_ = entry.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := entry.Read(make([]byte, 1)); !isTimeoutErr(err) {
		t.Fatalf("握完 mTLS 的入口连接被 owner 关掉：%v", err)
	}
}

// 经入口转来、不发票据的空连接（审查实测：8 个来源各 64 条）不能把 owner 占满：原来握完 mTLS 就计入 512、
// 满了拒新，正常用户经同一入口的 DialAsymmetric 报认证失败。现在它们按转交头里的原始来源占未准入名额
// （同源满了踢最老的），回出 {1,0} 才计入 512。
func TestFlessOwnerRelayAdmitsUserUnderRelayedFlood(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ownerConfig, entryConfig := flessRelayPKI(t, net.JoinHostPort("127.0.0.1", reserveTCPPortText(t)))
	raw, _, _ := anyTLSRealityRaw(t, "127.0.0.1:9")
	raw["wire_version"], raw["carrier"], raw["topology"], raw["scope"], raw["relay"] = 1, "direct", "asymmetric", strings.Repeat("01", 16), ownerConfig
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	value, err := newFlessAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	owner := value.(*flessAdapter)
	if err := owner.AddUsers([]core.User{{ID: 9901, UUID: "public-fless-fixture"}}); err != nil {
		t.Fatal(err)
	}
	if err := owner.startListeners(ctx, spec, AdapterHooks{DataPlane: flessRejectPlane{t}}, []flessListener{{listener: listener, carrier: "direct"}}); err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	security, err := (&flessRelayConfig{Role: "entry", CertPath: entryConfig["cert_path"].(string), KeyPath: entryConfig["key_path"].(string),
		CAPath: entryConfig["ca_path"].(string), PeerPins: entryConfig["peer_pins"].([]string), ServerName: entryConfig["server_name"].(string)}).security()
	if err != nil {
		t.Fatal(err)
	}
	var scope [16]byte
	for i := range scope {
		scope[i] = 1
	}
	address := ownerConfig["address"].(string)
	entry, err := flesswire.NewEntryRelay(ctx, flesswire.EntryRelayOptions{Scope: scope, Security: security,
		Dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", address) }})
	if err != nil {
		t.Fatal(err)
	}
	defer entry.Close()
	forward := func(source string) net.Conn {
		left, right := net.Pipe()
		t.Cleanup(func() { _ = left.Close() })
		go func() {
			_ = entry.Forward(ctx, addrConn{Conn: right, addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(source))}, nil)
		}()
		return left
	}
	pending := func() int {
		owner.ownerPending.mu.Lock()
		defer owner.ownerPending.mu.Unlock()
		return owner.ownerPending.all.Len()
	}
	waitPending := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(8 * time.Second); pending() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("未准入名额 %d，等不到 %d", pending(), want)
			}
		}
	}
	// 转交连接到 owner 都来自入口这一个地址，握手阶段按来源只有 64 条：一次开 512 条会互相踢掉握手。
	// 每 32 条等它们握完、进了未准入名册再开下一批，最后停在 512 条空连接上（审查的场景）。
	firstSource := make([]net.Conn, 0, flessPreauthPerSource)
	for source := range 8 {
		for port := range flessPreauthPerSource {
			conn := forward(fmt.Sprintf("198.51.100.%d:%d", source+1, 1000+port))
			if source == 0 {
				firstSource = append(firstSource, conn)
			}
			if n := source*flessPreauthPerSource + port + 1; n%32 == 0 {
				waitPending(n)
			}
		}
	}
	client, err := flesswire.DialAsymmetric(ctx, ctx, flesswire.AsymmetricClientOptions{Scope: scope, UserID: 9901, Password: "public-fless-fixture",
		Dial: func(context.Context, byte) (net.Conn, error) { return forward("203.0.113.9:4444"), nil }})
	if err != nil {
		t.Fatalf("经入口转来的空连接占满后正常用户建不了会话：%v", err)
	}
	_ = client.Close()
	// 同一来源再来一条：踢掉这个来源最老的一条，名额总数不变。
	closed := make(chan struct{}, len(firstSource))
	for _, conn := range firstSource {
		go func() {
			if _, err := conn.Read(make([]byte, 1)); err != nil {
				closed <- struct{}{}
			}
		}()
	}
	forward("198.51.100.1:2000")
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("同源超出未准入名额时最老的一条没被踢")
	}
	waitPending(8 * flessPreauthPerSource)
}
