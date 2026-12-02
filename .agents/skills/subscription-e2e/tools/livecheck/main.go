// livecheck：用订阅里的 sing-box 出站去连一台真实在线的节点，统计客户端这一侧的字节数。
//
// 与 e2e 的区别：e2e 在本机起 pdnd 入站再连，这里连的是线上节点，所以只能证明「订阅给的出站真的能
// 连通、字节数对得上」，不证明节点端内部行为。订阅里的 TUN 入站、DNS、规则集一律不要（要 root、要联网
// 下规则），只留指定出站，换成本机一个 SOCKS 入站。
//
// 字节数的口径：计在出站拨出的那条 TCP 连接上（TLS 之上、代理之下的那一层不算，算的是 SOCKS 出口这条
// 连接里实际收发的字节，也就是节点端按流量统计的那一层再加协议头）。
//
// 用法：livecheck -config sub.singbox.json -outbound <tag> [-down 5000000] [-up 1000000] [-n 1]
// 输出：一行 JSON：{"outbound","ok","down_bytes_body","up_bytes_body","conn_rx","conn_tx","elapsed_ms","err"}。
package main

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	"golang.org/x/net/proxy"
)

type countConn struct {
	net.Conn
	rx, tx *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.rx.Add(int64(n))
	return n, err
}

func (c countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.tx.Add(int64(n))
	return n, err
}

type result struct {
	Outbound string `json:"outbound"`
	OK       bool   `json:"ok"`
	DownBody int64  `json:"down_bytes_body"`
	UpBody   int64  `json:"up_bytes_body"`
	ConnRx   int64  `json:"conn_rx"`
	ConnTx   int64  `json:"conn_tx"`
	Elapsed  int64  `json:"elapsed_ms"`
	Err      string `json:"err,omitempty"`
}

func main() {
	config := flag.String("config", "", "订阅里的 sing-box 配置文件")
	tag := flag.String("outbound", "", "要测的出站 tag")
	down := flag.Int64("down", 5_000_000, "下载字节数")
	up := flag.Int64("up", 1_000_000, "上传字节数")
	port := flag.Int("port", 17891, "本机 SOCKS 入站端口")
	flag.Parse()
	res := result{Outbound: *tag}
	fail := func(err error) {
		res.Err = err.Error()
		b, _ := stdjson.Marshal(res)
		fmt.Println(string(b))
		os.Exit(1)
	}
	raw, err := os.ReadFile(*config)
	if err != nil {
		fail(err)
	}
	var cfg map[string]any
	if err := stdjson.Unmarshal(raw, &cfg); err != nil {
		fail(err)
	}
	var picked, direct map[string]any
	outs, _ := cfg["outbounds"].([]any)
	for _, o := range outs {
		m, ok := o.(map[string]any)
		if !ok {
			continue
		}
		switch m["tag"] {
		case *tag:
			picked = m
		case "direct":
			direct = m
		}
	}
	if picked == nil {
		fail(fmt.Errorf("订阅里没有出站 %q", *tag))
	}
	if direct == nil {
		direct = map[string]any{"type": "direct", "tag": "direct"}
	}
	mini := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"inbounds":  []any{map[string]any{"type": "socks", "tag": "in", "listen": "127.0.0.1", "listen_port": *port}},
		"outbounds": []any{picked, direct},
		"route":     map[string]any{"final": *tag},
	}
	content, _ := stdjson.Marshal(mini)
	ctx := include.Context(context.Background())
	opts, err := json.UnmarshalExtendedContext[option.Options](ctx, content)
	if err != nil {
		fail(err)
	}
	b, err := box.New(box.Options{Context: ctx, Options: opts})
	if err != nil {
		fail(err)
	}
	if err := b.Start(); err != nil {
		fail(err)
	}
	defer b.Close()

	var rx, tx atomic.Int64
	socks, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", *port), nil, proxy.Direct)
	if err != nil {
		fail(err)
	}
	// 计数垫在 SOCKS 连接之下、HTTP/TLS 之上：数的是代理隧道里这一条流收发的全部字节。
	client := &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := socks.(proxy.ContextDialer).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return countConn{Conn: c, rx: &rx, tx: &tx}, nil
		},
		DisableKeepAlives: true,
	}}
	start := time.Now()
	resp, err := client.Get(fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", *down))
	if err != nil {
		res.Elapsed = time.Since(start).Milliseconds()
		fail(fmt.Errorf("download: %w", err))
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	res.DownBody = n
	if err != nil || resp.StatusCode != 200 || n != *down {
		res.Elapsed = time.Since(start).Milliseconds()
		fail(fmt.Errorf("download status=%d got=%d want=%d err=%v", resp.StatusCode, n, *down, err))
	}
	if *up > 0 {
		r2, err := client.Post("https://speed.cloudflare.com/__up", "application/octet-stream", bytes.NewReader(make([]byte, *up)))
		if err != nil {
			res.Elapsed = time.Since(start).Milliseconds()
			fail(fmt.Errorf("upload: %w", err))
		}
		_, _ = io.Copy(io.Discard, r2.Body)
		r2.Body.Close()
		if r2.StatusCode != 200 {
			fail(fmt.Errorf("upload status=%d", r2.StatusCode))
		}
		res.UpBody = *up
	}
	res.OK, res.ConnRx, res.ConnTx = true, rx.Load(), tx.Load()
	res.Elapsed = time.Since(start).Milliseconds()
	out, _ := stdjson.Marshal(res)
	fmt.Println(string(out))
}
