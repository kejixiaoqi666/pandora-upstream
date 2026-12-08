package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// 节点真连：把订阅里的节点原样交给官方 mihomo，经它的控制接口对每个节点做一次延迟测试
// （完整握手后经节点打开 node_test_url），和用户的客户端走同一条路。只做握手完整的连接：
// 光连端口不握手像端口扫描，会被节点防御标成扫描源。

const (
	nodeTimeout  = 10 * time.Second
	nodeParallel = 4
)

type mihomoRunner struct {
	bin string
	dir string // mihomo 的工作目录（缓存文件），放在数据目录下
}

// testNodes 返回每个节点名的结论：空串是通，非空是失败原因。mihomo 自己起不来时返回 err。
func (m *mihomoRunner) testNodes(ctx context.Context, proxies []map[string]any, testURL string) (map[string]string, error) {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	secret := randHex(16)
	cfg := map[string]any{
		"mode":                "rule",
		"log-level":           "warning",
		"ipv6":                true,
		"external-controller": fmt.Sprintf("127.0.0.1:%d", port),
		"secret":              secret,
		"profile":             map[string]any{"store-selected": false, "store-fake-ip": false},
		"proxies":             proxies,
		"rules":               []string{"MATCH,DIRECT"},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(m.dir, "config.yaml")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		return nil, err
	}
	defer os.Remove(cfgPath)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var logs bytes.Buffer
	cmd := exec.CommandContext(runCtx, m.bin, "-d", m.dir, "-f", cfgPath)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("起不来 mihomo：%w", err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()

	api := &mihomoAPI{base: fmt.Sprintf("http://127.0.0.1:%d", port), secret: secret, client: &http.Client{Timeout: nodeTimeout + 5*time.Second}}
	if err := api.waitReady(ctx, 20*time.Second); err != nil {
		return nil, fmt.Errorf("mihomo 没起来（%v）：%s", err, tail(logs.String(), 300))
	}

	out := make(map[string]string, len(proxies))
	var mu sync.Mutex
	sem := make(chan struct{}, nodeParallel)
	var wg sync.WaitGroup
	for _, px := range proxies {
		name, _ := px["name"].(string)
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			msg := api.delay(ctx, name, testURL)
			mu.Lock()
			out[name] = msg
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out, nil
}

type mihomoAPI struct {
	base, secret string
	client       *http.Client
}

func (a *mihomoAPI) call(ctx context.Context, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.secret)
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, b, err
}

func (a *mihomoAPI) waitReady(ctx context.Context, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		code, _, err := a.call(ctx, "/version")
		if err == nil && code == http.StatusOK {
			return nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("控制接口回 %d", code)
			}
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// delay 测一个节点：通返回空串，否则返回原因（mihomo 的原话，不带地址）。
func (a *mihomoAPI) delay(ctx context.Context, name, testURL string) string {
	q := url.Values{"url": {testURL}, "timeout": {strconv.Itoa(int(nodeTimeout / time.Millisecond))}}
	code, body, err := a.call(ctx, "/proxies/"+url.PathEscape(name)+"/delay?"+q.Encode())
	if err != nil {
		return "测不了：" + errText(err)
	}
	var r struct {
		Delay   int    `json:"delay"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &r)
	if code == http.StatusOK && r.Delay > 0 {
		return ""
	}
	if r.Message == "" {
		r.Message = fmt.Sprintf("控制接口回 %d", code)
	}
	switch code {
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		return "连不通：超时（" + r.Message + "）"
	}
	return "连不通：" + r.Message
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
