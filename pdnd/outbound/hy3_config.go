package outbound

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
)

const hy3ClientCaps = hy3wire.CapFEC | hy3wire.CapObfs2 | hy3wire.CapTCPFallback

// ValidateHY3Settings 与出站构造共用解析器，仅校验配置，不拨号或监听。
func ValidateHY3Settings(settings map[string]any) error {
	_, _, err := hy3Settings(settings)
	return err
}

func hy3Settings(settings map[string]any) (HY3Config, hy3client.Options, error) {
	b, err := json.Marshal(settings)
	if err != nil {
		return HY3Config{}, hy3client.Options{}, errors.New("hy3 配置无法编码")
	}
	return parseHY3Config(b)
}

func parseHY3Config(b []byte) (HY3Config, hy3client.Options, error) {
	var cfg HY3Config
	var opts hy3client.Options
	if err := jsoncheck.Object(b); err != nil {
		return cfg, opts, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, opts, errors.New("hy3 配置字段或类型不合法")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return cfg, opts, errors.New("hy3 配置只能有一个对象")
	}
	if cfg.Server == "" || strings.ContainsAny(cfg.Server, " /\\\t\n\r") || cfg.ServerPort == 0 || cfg.Password == "" {
		return cfg, opts, errors.New("hy3 需要有效 server、server_port 和 password")
	}
	if cfg.Mode != "" && cfg.Mode != "turbo" {
		return cfg, opts, errors.New("hy3 客户端当前仅支持 turbo")
	}
	// 尚未完成执行语义的能力明确拒绝，不能只在请求头声称支持。
	caps, err := hy3wire.ParseCapsStrict(cfg.Caps)
	if err != nil {
		return cfg, opts, errors.New("hy3 能力名称不合法")
	}
	if caps & ^hy3ClientCaps != 0 {
		return cfg, opts, errors.New("hy3 客户端暂未支持指定扩展")
	}
	if cfg.FECGroup != 0 && (!caps.Has(hy3wire.CapFEC) || cfg.FECGroup < 2 || cfg.FECGroup > 32) {
		return cfg, opts, errors.New("hy3 fec_group 需要 fec 能力且在 2–32 内")
	}
	if cfg.Obfs != "" && cfg.Obfs != "obfs2" {
		return cfg, opts, errors.New("hy3 客户端暂只支持 obfs2 混淆")
	}
	if (cfg.Obfs == "obfs2") != (cfg.ObfsPassword != "") {
		return cfg, opts, errors.New("hy3 obfs2 类型与密码必须同时设置")
	}
	if caps.Has(hy3wire.CapObfs2) && cfg.Obfs != "obfs2" {
		return cfg, opts, errors.New("hy3 obfs2 能力需要相应混淆配置")
	}
	if cfg.TCPFallback && cfg.Obfs != "" {
		return cfg, opts, errors.New("hy3 TCP 回落不接受额外 UDP 混淆")
	}
	tlsConf := &tls.Config{ServerName: cfg.ServerName, MinVersion: tls.VersionTLS13}
	if tlsConf.ServerName == "" {
		tlsConf.ServerName = cfg.Server
	}
	if cfg.CertificateSHA256 != "" {
		pin, err := hex.DecodeString(cfg.CertificateSHA256)
		if err != nil || len(pin) != sha256.Size {
			return cfg, opts, errors.New("hy3 certificate_sha256 必须为 64 位十六进制")
		}
		tlsConf.InsecureSkipVerify = true //nolint:gosec // 由 VerifyConnection 按叶子证书 SHA-256 钉扎校验并禁用会话票据恢复
		tlsConf.SessionTicketsDisabled = true
		tlsConf.VerifyConnection = verifyCertPin(pin, errors.New("hy3 缺少证书"), errors.New("hy3 证书钉扎不匹配"))
	} else {
		tlsConf.InsecureSkipVerify = cfg.Insecure
	}
	opts = hy3client.Options{Server: net.JoinHostPort(cfg.Server, strconv.Itoa(int(cfg.ServerPort))), Password: cfg.Password,
		TLS: tlsConf, Obfs2Password: cfg.ObfsPassword, Caps: caps, FECGroup: cfg.FECGroup, TCPFallback: cfg.TCPFallback}
	return cfg, opts, nil
}

// verifyCertPin 返回同时覆盖首次握手与 TLS 会话恢复的叶子证书 SHA-256 钉扎校验器。
func verifyCertPin(pin []byte, missingErr, mismatchErr error) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return missingErr
		}
		got := sha256.Sum256(cs.PeerCertificates[0].Raw)
		if subtle.ConstantTimeCompare(got[:], pin) != 1 {
			return mismatchErr
		}
		return nil
	}
}
