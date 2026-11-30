package flesswire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type relayProcessConfig struct {
	Certificate []byte
	Key         []byte
	CA          []byte
	Pins        [][32]byte
	Scope       [16]byte
}

type relayProcessResult struct {
	Starts int32
	Live   int
	Bytes  int
}

// 子进程只从私有stdin取得本次生成的测试PKI，不使用工作目录里的部署配置。
func TestOwnerRelayProcessHelper(t *testing.T) {
	if os.Getenv("PANDORA_FLESS_OWNER_HELPER") != "1" {
		t.Skip("只由独立进程回归启动")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	input := json.NewDecoder(os.Stdin)
	var cfg relayProcessConfig
	if input.Decode(&cfg) != nil {
		t.Fatal("子进程测试配置无效")
	}
	certificate, err := tls.X509KeyPair(cfg.Certificate, cfg.Key)
	if err != nil {
		t.Fatal("子进程测试证书无效")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cfg.CA) {
		t.Fatal("子进程测试信任根无效")
	}
	var starts atomic.Int32
	owner, err := NewAsymmetricServer(ctx, AsymmetricServerOptions{Scope: cfg.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == 9901 },
		Handle: func(_ context.Context, _ int64, conn net.Conn) {
			starts.Add(1)
			if _, err := io.Copy(conn, conn); err == nil {
				_ = conn.(interface{ CloseWrite() error }).CloseWrite()
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	relay, err := NewOwnerRelay(ctx, owner, RelaySecurity{Certificate: certificate, PeerCA: pool, PeerPins: cfg.Pins})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var workers sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() { defer workers.Done(); _ = relay.ServeConn(ctx, conn, OwnerRelayHooks{}) }()
		}
	}()
	if err := json.NewEncoder(os.Stdout).Encode(listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	var stop string
	if input.Decode(&stop) != nil || stop != "stop" {
		t.Error("子进程缺少正常结束命令")
	}
	_ = listener.Close()
	<-acceptDone
	_ = relay.Close()
	_ = owner.Close()
	workers.Wait()
	owner.owner.mu.Lock()
	live := len(owner.owner.sessions)
	owner.owner.mu.Unlock()
	owner.budget.mu.Lock()
	used := owner.budget.used
	owner.budget.mu.Unlock()
	if err := json.NewEncoder(os.Stdout).Encode(relayProcessResult{Starts: starts.Load(), Live: live, Bytes: used}); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerRelaySeparateProcessConcurrentMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	serverSecurity, clientSecurity := relaySecurityFixture(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestOwnerRelayProcessHelper$", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), "PANDORA_FLESS_OWNER_HELPER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		_ = stdin.Close()
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	key, err := x509.MarshalPKCS8PrivateKey(serverSecurity.Certificate.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	claims := fixtureDirectionClaims()
	config := relayProcessConfig{Key: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), Pins: serverSecurity.PeerPins, Scope: claims.Scope}
	for _, der := range serverSecurity.Certificate.Certificate {
		config.Certificate = append(config.Certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	config.CA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverSecurity.Certificate.Certificate[1]})
	encoder := json.NewEncoder(stdin)
	if err := encoder.Encode(config); err != nil {
		t.Fatal("发送子进程测试配置失败")
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal("子进程未发布回环监听")
	}
	var address string
	if json.Unmarshal(line, &address) != nil {
		t.Fatal("子进程监听响应无效")
	}
	endpoint, err := net.ResolveTCPAddr("tcp", address)
	if err != nil || !endpoint.IP.IsLoopback() || endpoint.Port == 0 {
		t.Fatal("子进程没有使用回环临时端口")
	}
	entry, err := NewEntryRelay(ctx, EntryRelayOptions{Scope: claims.Scope, Security: clientSecurity,
		Dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", address) }})
	if err != nil {
		t.Fatal(err)
	}
	defer entry.Close()
	clients := make([]*AsymmetricConn, 16)
	defer func() {
		for _, client := range clients {
			if client != nil {
				_ = client.Close()
			}
		}
	}()
	for i := range clients {
		clients[i], err = DialAsymmetric(ctx, ctx, AsymmetricClientOptions{Scope: claims.Scope, UserID: 9901, Password: "public-direction-fixture",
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
	}
	done := make(chan error, len(clients))
	for i, client := range clients {
		go func() {
			done <- func() error {
				payload := bytes.Repeat([]byte(fmt.Sprintf("process-%02d/", i)), 4096)
				for round := range 3 {
					if round > 0 {
						if err := client.MigrateDownlink(ctx); err != nil {
							return err
						}
					}
					writeDone := make(chan error, 1)
					go func() { _, err := client.Write(payload); writeDone <- err }()
					got := make([]byte, len(payload))
					_, readErr := io.ReadFull(client, got)
					if readErr != nil {
						_ = client.Close()
					}
					writeErr := <-writeDone
					if readErr != nil {
						return readErr
					}
					if writeErr != nil {
						return writeErr
					}
					if !bytes.Equal(got, payload) {
						return io.ErrUnexpectedEOF
					}
				}
				if err := client.CloseWrite(); err != nil {
					return err
				}
				if _, err := io.ReadAll(client); err != nil {
					return err
				}
				return client.Close()
			}()
		}()
	}
	for range clients {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	_ = entry.Close()
	if err := encoder.Encode("stop"); err != nil {
		t.Fatal("结束子进程失败")
	}
	_ = stdin.Close()
	line, err = reader.ReadBytes('\n')
	if err != nil {
		t.Fatal("子进程没有回报清理结果")
	}
	var result relayProcessResult
	if json.Unmarshal(line, &result) != nil {
		t.Fatal("子进程清理结果无效")
	}
	_, _ = io.Copy(io.Discard, reader)
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatalf("owner独立进程失败：%v，日志=%s", err, stderr.String())
	}
	if result.Starts != 16 || result.Live != 0 || result.Bytes != 0 {
		t.Fatalf("独立进程结果=%+v", result)
	}
}
