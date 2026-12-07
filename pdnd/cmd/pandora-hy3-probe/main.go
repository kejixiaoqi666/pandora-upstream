// pandora-hy3-probe 是 HY3 的验收探针：用参考客户端（hy3wire/client）连一个节点，
// 报告协商出的能力，走一次 TCP（HTTP HEAD）与一次 UDP（DNS 查询），给出耗时。
//
// 口令只从文件读（-password-file、-obfs2-file，建议 0600），不从命令行参数传：
// 命令行会进进程列表与 shell 历史。
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	server := flag.String("server", "", "节点地址 host:port")
	passwordFile := flag.String("password-file", "", "用户口令文件")
	obfs2File := flag.String("obfs2-file", "", "obfs2 口令文件（节点开了 obfs2 时给）")
	sni := flag.String("sni", "", "TLS SNI")
	pin := flag.String("pin", "", "证书 SHA-256 指纹（小写 hex）；给了就只认这张证书")
	insecure := flag.Bool("insecure", false, "不校验证书（只在没有指纹时用）")
	caps := flag.String("caps", "", "声明的 HY3 能力，逗号分隔")
	tcpTarget := flag.String("tcp", "www.example.com:80", "TCP 测试目标")
	udpTarget := flag.String("udp", "1.1.1.1:53", "UDP（DNS）测试目标")
	timeout := flag.Duration("timeout", 15*time.Second, "总时限")
	fecGroup := flag.Int("fec", 0, "FEC 组大小（-caps 含 fec 时用，0 为缺省 8）")
	mp := flag.Bool("mp", false, "再开一条路径并进会话组（-caps 要含 mp）")
	tcpFallback := flag.Bool("tcp-fallback", false, "走 TCP 回落（节点要开 tcp-fallback）")
	flag.Parse()
	if *server == "" || *passwordFile == "" {
		return errors.New("-server 与 -password-file 必填")
	}
	password, err := readSecret(*passwordFile)
	if err != nil {
		return err
	}
	var obfs2 string
	if *obfs2File != "" {
		if obfs2, err = readSecret(*obfs2File); err != nil {
			return err
		}
	}
	declared, err := hy3wire.ParseCapsStrict(*caps)
	if err != nil {
		return err
	}
	tlsConf, err := probeTLS(*sni, *pin, *insecure)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	start := time.Now()
	client, err := hy3client.Dial(ctx, hy3client.Options{Server: *server, Password: password, Obfs2Password: obfs2, TLS: tlsConf, Caps: declared, FECGroup: *fecGroup, TCPFallback: *tcpFallback})
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer client.Close()
	fmt.Printf("auth ok in %v, caps=%q\n", time.Since(start).Round(time.Millisecond), client.Caps.String())
	if *mp {
		// 第二条路径：另开一个本地 UDP socket（真机上是另一张网卡）并进同一个会话组。
		if err := client.AddPath(ctx, hy3client.Options{Server: *server, Password: password, Obfs2Password: obfs2, TLS: tlsConf, Caps: declared, FECGroup: *fecGroup}); err != nil {
			return fmt.Errorf("add path: %w", err)
		}
		fmt.Println("multipath: second path joined")
	}
	if client.Caps.Has(hy3wire.CapPortPool) {
		ports, interval, err := client.PortPool()
		fmt.Printf("port pool: %v every %v (err=%v)\n", ports, interval, err)
	}

	if err := probeTCP(ctx, client, *tcpTarget); err != nil {
		return fmt.Errorf("tcp: %w", err)
	}
	if err := probeUDP(ctx, client, *udpTarget); err != nil {
		return fmt.Errorf("udp: %w", err)
	}
	stats := client.QUIC(0).ConnectionStats()
	fmt.Printf("rtt %v, lost %d, fec recovered %d\n", stats.SmoothedRTT.Round(time.Millisecond), stats.PacketsLost, client.FECRecovered())
	return nil
}

func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func probeTLS(sni, pin string, insecure bool) (*tls.Config, error) {
	conf := &tls.Config{ServerName: sni, MinVersion: tls.VersionTLS13}
	switch {
	case pin != "":
		want, err := hex.DecodeString(pin)
		if err != nil || len(want) != sha256.Size {
			return nil, errors.New("-pin 要 64 位小写 hex")
		}
		conf.InsecureSkipVerify = true //nolint:gosec // 由 VerifyConnection 按叶子证书 SHA-256 钉扎校验并禁用会话票据恢复
		conf.SessionTicketsDisabled = true
		conf.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no certificate")
			}
			if sum := sha256.Sum256(cs.PeerCertificates[0].Raw); subtle.ConstantTimeCompare(sum[:], want) != 1 {
				return errors.New("certificate fingerprint mismatch")
			}
			return nil
		}
	case insecure:
		conf.InsecureSkipVerify = true
	}
	return conf, nil
}

func probeTCP(ctx context.Context, client *hy3client.Client, target string) error {
	start := time.Now()
	conn, err := client.DialTCP(ctx, target)
	if err != nil {
		return err
	}
	defer conn.Close()
	host, _, _ := net.SplitHostPort(target)
	if _, err := fmt.Fprintf(conn, "HEAD / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", host); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err
	}
	fmt.Printf("tcp %s: %q in %v\n", target, strings.TrimSpace(line), time.Since(start).Round(time.Millisecond))
	return nil
}

// probeUDP 发一个 A 记录查询（example.com），收到同 ID 的回答算通。
func probeUDP(ctx context.Context, client *hy3client.Client, target string) error {
	session, err := client.ListenUDP()
	if err != nil {
		return err
	}
	defer session.Close()
	query := []byte{0x12, 0x34, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, label := range []string{"example", "com"} {
		query = append(append(query, byte(len(label))), label...)
	}
	query = append(query, 0, 0, 1, 0, 1)
	start := time.Now()
	if err := session.WriteTo(query, target); err != nil {
		return err
	}
	reply, err := session.ReadFrom(ctx)
	if err != nil {
		return err
	}
	if len(reply.Data) < 12 || binary.BigEndian.Uint16(reply.Data) != 0x1234 {
		return errors.New("unexpected DNS reply")
	}
	fmt.Printf("udp %s: %d bytes in %v\n", target, len(reply.Data), time.Since(start).Round(time.Millisecond))
	return nil
}
