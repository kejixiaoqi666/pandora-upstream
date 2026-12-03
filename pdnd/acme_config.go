// pdnd 的 ACME 配置：证书自动申请与续期参数的解析与合法性校验（证书目录见 docs/node-certificates.md）。
package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/aegispanel/nodeagent/certs"
)

// acmeConfig 是自动申请入站证书（Let's Encrypt）的可选设置，见 docs/node-certificates.md。
// 生产上整段不写：用 Let's Encrypt 生产环境、本机 80 端口做 HTTP-01 验证、系统根证书。
// 这几项只给验收与测试（pebble、LE staging）改。
type acmeConfig struct {
	// DirectoryURL 是 ACME 目录地址（https）；空 = Let's Encrypt 生产环境。
	// 改了只影响以后的申请：已落盘的证书照常服务到续期，要立刻换得删掉 <cache_dir>/acme/certs/（docs/node-certificates.md 1.8）。
	DirectoryURL string `json:"directory_url"`
	// HTTPPort 是 HTTP-01 验证在本机监听的端口；0 = 80。CA 总是连公网 80，只有 80 前面另有转发时才改。
	HTTPPort int `json:"http_port"`
	// CAFile 是额外信任的 CA 证书（PEM），连测试 CA 时用；空 = 只信系统根。
	CAFile string `json:"ca_file"`
}

// validate 只查形状；ca_file 读不读得了在 newCertManagerAt 里报。
func (a acmeConfig) validate() error {
	if s := strings.TrimSpace(a.DirectoryURL); s != "" {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("acme.directory_url 必须是 https:// 开头的完整地址")
		}
	}
	if a.HTTPPort < 0 || a.HTTPPort > 65535 {
		return fmt.Errorf("acme.http_port 超出范围：%d", a.HTTPPort)
	}
	return nil
}

// newCertManagerAt 按配置建证书管理（还没联网：账户等第一次要下单时才注册），落盘目录由调用方给：
// 每个面板一个目录（主面板 <cache_dir>/acme，其余 <cache_dir>/panels/<名字>/acme），账户、证书与吊销互不相干。
// keepLegoLogger 见 certs.Options.KeepLegoLogger。
func newCertManagerAt(c *config, log *slog.Logger, dir string, keepLegoLogger bool) (*certs.Manager, error) {
	opts := certs.Options{
		Dir:            dir,
		DirectoryURL:   strings.TrimSpace(c.ACME.DirectoryURL),
		HTTPPort:       c.ACME.HTTPPort,
		Logger:         log,
		KeepLegoLogger: keepLegoLogger,
	}
	if path := strings.TrimSpace(c.ACME.CAFile); path != "" {
		pemBytes, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("acme.ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("acme.ca_file: %s 里没有可用的 PEM 证书", path)
		}
		opts.RootCAs = pool
	}
	return certs.New(opts)
}
