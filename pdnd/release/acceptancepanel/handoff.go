package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sagernet/quic-go"
	ss "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"
)

// 脚本在独立的 PID、网络和挂载空间里启动这个进程。失败时 PID 1 退出，
// 内核回收两代节点；固定端口只在这个空间里用。
const native = "/usr/local/bin/pandora-native"

func check(err error) {
	if err != nil {
		_ = log.Output(2, err.Error())
		os.Exit(1)
	}
}

func runHandoff() {
	if os.Getpid() != 1 {
		log.Fatal("请用 runtime-acceptance.sh 在隔离空间里运行")
	}
	ca, err := newPKI()
	check(err)
	cert, err := ca.serverCert("127.0.0.1")
	check(err)
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	check(err)
	check(os.WriteFile("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600))
	check(os.WriteFile("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	panel, err := newFakePanel(options{serverName: "127.0.0.1", nodePort: 21001, token: uuid.NewString(), nodes: []nodeSpec{
		{Type: "shadowsocks", Config: []byte(`{"server_port":21001,"method":"aes-128-gcm"}`)},
		{Type: "tuic", Config: []byte(`{"server_port":21002,"cert_path":"/var/lib/pandora-native/cert.pem","key_path":"/var/lib/pandora-native/key.pem"}`)},
	}})
	check(err)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err)
	go func() { check(panel.serve(l)) }()
	enroll := exec.Command(native, "enroll", "--panel", l.Addr().String(), "--ca-sha256", panel.caFingerprint(), "--token-stdin", "--identity-dir", "/var/lib/pandora-native/identity")
	enroll.Stdin = strings.NewReader(panel.token + "\n")
	enroll.Stderr = os.Stderr
	check(enroll.Run())
	config := fmt.Sprintf(`{"runtime":{"allow_private_destinations":true},"panel":{"address":%q,"identity_dir":"/var/lib/pandora-native/identity"}}`, l.Addr().String())
	check(os.WriteFile("config.json", []byte(config), 0600))
	notify, err := net.ListenPacket("unixgram", "/var/lib/pandora-native/notify")
	check(err)
	old := exec.Command(native, "-c", "/var/lib/pandora-native/config.json")
	old.Env = append(os.Environ(), "NOTIFY_SOCKET="+notify.LocalAddr().String())
	old.Stdout, old.Stderr = os.Stderr, os.Stderr
	check(old.Start())
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		panel.mu.Lock()
		ready := panel.state.UsersAcksOK == 2 && slices.Contains(panel.state.ConfigPhases, "CONFIG_PHASE_HEALTH_PASSED")
		panel.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(end) {
			log.Fatal("两路入站未就绪")
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.caCert)
	before := openFlows(panel.userUUID, roots)
	before.probe("before", old.Process.Pid)
	reload := exec.Command(native, "reload")
	reload.Stderr = os.Stderr
	check(reload.Run())
	check(notify.SetDeadline(time.Now().Add(3 * time.Second)))
	var msg [128]byte
	n, _, err := notify.ReadFrom(msg[:])
	check(err)
	var pid int
	_, err = fmt.Sscanf(string(msg[:n]), "MAINPID=%d", &pid)
	check(err)
	if pid <= 1 || pid == old.Process.Pid {
		log.Fatal("主进程未更换")
	}
	before.probe("continued", old.Process.Pid)
	after := openFlows(panel.userUUID, roots)
	after.probe("new", pid)
	before.probe("still-old", old.Process.Pid)
	after.probe("still-new", pid)
	fmt.Printf(`{"handoff":["tcp","udp","quic"],"old_pid":%d,"new_pid":%d}`+"\n", old.Process.Pid, pid)
}

type flows struct {
	tcp       net.Conn
	quic      *quic.Stream
	udp       net.PacketConn
	upstream  *net.UDPConn
	peer      string
	echoPort  int
	streamIDs map[string]uuid.UUID
}

func openFlows(password string, roots *x509.CertPool) *flows {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	method, err := ss.CreateMethod(ctx, "aes-128-gcm", ss.MethodOptions{Password: password})
	check(err)
	tcp, err := net.DialTimeout("tcp4", "127.0.0.1:21001", 3*time.Second)
	check(err)
	udp, err := net.Dial("udp4", "127.0.0.1:21001")
	check(err)
	up, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	check(err)
	f := &flows{udp: method.DialPacketConn(udp), upstream: up, streamIDs: make(map[string]uuid.UUID)}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err)
	f.echoPort = listener.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := listener.Accept()
			check(err)
			go echoStream(c)
		}
	}()
	f.tcp = method.DialEarlyConn(tcp, M.ParseSocksaddr(listener.Addr().String()))
	// TUIC v5：直接持有底层 QUIC 流，不允许客户端库重拨掩盖断线。
	conn, err := quic.DialAddr(ctx, "127.0.0.1:21002", &tls.Config{ServerName: "127.0.0.1", NextProtos: []string{"h3"}, RootCAs: roots}, &quic.Config{EnableDatagrams: true})
	check(err)
	id := uuid.MustParse(password)
	state := conn.ConnectionState()
	token, err := state.TLS.ExportKeyingMaterial(string(id[:]), []byte(password), 32)
	check(err)
	auth, err := conn.OpenUniStreamSync(ctx)
	check(err)
	_, err = auth.Write(append(append([]byte{5, 0}, id[:]...), token...))
	check(err)
	check(auth.Close())
	f.quic, err = conn.OpenStreamSync(ctx)
	check(err)
	_, err = f.quic.Write(binary.BigEndian.AppendUint16([]byte{5, 1, 1, 127, 0, 0, 1}, uint16(f.echoPort)))
	check(err)
	return f
}

// 每条上游流有自己的标记，原连接还开着但请求改走另一条也必须失败。
func echoStream(c net.Conn) {
	defer c.Close()
	id := uuid.New()
	var payload [32]byte
	for {
		_, err := io.ReadFull(c, payload[:])
		check(err)
		_, err = c.Write(append(id[:], payload[:]...))
		check(err)
	}
}

func (f *flows) probe(stage string, pid int) {
	for name, c := range map[string]interface {
		io.ReadWriter
		SetDeadline(time.Time) error
	}{"tcp": f.tcp, "quic": f.quic} {
		log.Printf("%s %s", stage, name)
		check(c.SetDeadline(time.Now().Add(4 * time.Second)))
		want := fmt.Sprintf("%-32s", name+stage)
		_, err := c.Write([]byte(want))
		check(err)
		var id uuid.UUID
		_, err = io.ReadFull(c, id[:])
		check(err)
		if prev, ok := f.streamIDs[name]; ok && prev != id {
			log.Fatalf("%s 上游流已更换", name)
		}
		f.streamIDs[name] = id
		buf := make([]byte, len(want))
		_, err = io.ReadFull(c, buf)
		check(err)
		if string(buf) != want {
			log.Fatal("流回显不符")
		}
	}
	log.Printf("%s udp", stage)
	end := time.Now().Add(4 * time.Second)
	check(f.udp.SetDeadline(end))
	check(f.upstream.SetDeadline(end))
	_, err := f.udp.WriteTo([]byte(stage), f.upstream.LocalAddr())
	check(err)
	buf := make([]byte, 2048)
	n, peer, err := f.upstream.ReadFrom(buf)
	check(err)
	if string(buf[:n]) != stage || (f.peer != "" && peer.String() != f.peer) {
		log.Fatalf("UDP 上游数据或会话已变：%s -> %s", f.peer, peer)
	}
	f.peer = peer.String()
	_, err = f.upstream.WriteTo(buf[:n], peer)
	check(err)
	n, from, err := f.udp.ReadFrom(buf)
	check(err)
	if string(buf[:n]) != stage || from.String() != f.upstream.LocalAddr().String() {
		log.Fatal("UDP 回显不符")
	}
	// 即使旧进程错误地接了全部新连接，回显也会成功。检查两条出站流
	// 和 UDP 出站套接字的属主，不看两代共享的入站监听。
	assertOwner("-Hntp", "dport", f.echoPort, pid, 2)
	assertOwner("-Huanp", "sport", peer.(*net.UDPAddr).Port, pid, 1)
	log.Printf("%s pid=%d UDP 上游=%s", stage, pid, peer)
}

func assertOwner(flags, field string, port, pid, count int) {
	out, err := exec.Command("ss", flags, field, "=", fmt.Sprintf(":%d", port)).Output()
	check(err)
	if strings.Count(string(out), fmt.Sprintf("pid=%d,", pid)) != count {
		log.Fatalf("端口 %d 应有 %d 条连接归 PID %d，实际：%s", port, count, pid, out)
	}
}
