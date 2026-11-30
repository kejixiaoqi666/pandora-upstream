package wire

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// CertAuthority 是传输层要的 CA 能力（*fleetsvc.CA 实现）：给出根证书、签服务端证书。
type CertAuthority interface {
	Certificate() *x509.Certificate
	IssueServerCert(hosts []string, now time.Time) (*tls.Certificate, error)
}

var _ CertAuthority = (*fleetsvc.CA)(nil)

// serverCertRenewBefore：服务端证书剩余不到这么久就换新。
const serverCertRenewBefore = 10 * 24 * time.Hour

// CertSource 给三条通道的 TLS 监听提供服务端证书：按 public_host 加后台设的通信域名签发，
// 主机列表变了或快到期就重签；重签失败且旧证书还没过期时继续用旧的。
type CertSource struct {
	ca    CertAuthority
	host  string
	extra func() []string
	now   func() time.Time
	log   *zap.Logger
	mu    sync.Mutex
	cur   *tls.Certificate
	sans  string // cur 签的时候的主机列表（换了就重签）
}

// NewCertSource 构造证书源并先签一张，签不出来直接报错（装配时就发现 CA 坏了）。
// extra 每次握手都会问，要便宜；可为 nil。
func NewCertSource(ca CertAuthority, host string, extra func() []string, log *zap.Logger) (*CertSource, error) {
	c := &CertSource{ca: ca, host: host, extra: extra, now: time.Now, log: log}
	if _, err := c.GetCertificate(nil); err != nil {
		return nil, err
	}
	return c, nil
}

// hosts 是现在该进证书的主机：配置的 public_host 在前，后台设的通信域名跟在后面（去重）。
func (c *CertSource) hosts() []string {
	out := []string{c.host}
	if c.extra != nil {
		for _, h := range c.extra() {
			if h != "" && h != c.host {
				out = append(out, h)
			}
		}
	}
	return out
}

// GetCertificate 可直接作 tls.Config.GetCertificate。
func (c *CertSource) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	hosts := c.hosts()
	sans := strings.Join(hosts, ",")
	if c.cur == nil || sans != c.sans || now.After(c.cur.Leaf.NotAfter.Add(-serverCertRenewBefore)) {
		nc, err := c.ca.IssueServerCert(hosts, now)
		if err != nil {
			if c.cur != nil && now.Before(c.cur.Leaf.NotAfter) {
				c.log.Warn("续签节点通道服务端证书失败，继续使用旧证书", zap.Error(err))
			} else {
				return nil, err
			}
		} else {
			c.cur, c.sans = nc, sans
			c.log.Info("节点通道服务端证书已更新", zap.Time("not_after", nc.Leaf.NotAfter))
		}
	}
	return c.cur, nil
}

// ServerTLS 是节点通道监听共用的 TLS 配置：TLS 1.3，客户端证书可选（只信面板 CA），服务端证书来自证书源。
// requireClient 为真时没有客户端证书就握手失败（WebSocket 里的内层 TLS 用）。
func ServerTLS(ca CertAuthority, certs *CertSource, requireClient bool) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(ca.Certificate())
	auth := tls.VerifyClientCertIfGiven
	if requireClient {
		auth = tls.RequireAndVerifyClientCert
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		ClientAuth:     auth,
		ClientCAs:      pool,
		GetCertificate: certs.GetCertificate,
	}
}

// AuthorizeTLS 按握手结果认节点：取经面板 CA 验证的叶子证书的 server_id 与序列号，查库确认身份有效，
// 把 server_id、实例号、序列号放进 ctx 并给 logger 挂 server_id（节点日志里 server_id 只在这里挂一次）。
// 没有经验证的客户端证书回 CodeUnauthenticated，身份失效回 CodeReenroll，查库失败回 CodeUnavailable。
func AuthorizeTLS(ctx context.Context, auth Authorizer, cs *tls.ConnectionState) (context.Context, *Error) {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return ctx, Errorf(CodeUnauthenticated, "需要面板签发的客户端证书")
	}
	leaf := cs.VerifiedChains[0][0]
	id, ok := fleetsvc.ServerIDFromCert(leaf)
	if !ok {
		return ctx, Errorf(CodeUnauthenticated, "需要面板签发的客户端证书")
	}
	instanceID, err := auth.AuthorizeInstance(ctx, id, leaf.SerialNumber)
	if err != nil {
		if errors.Is(err, service.ErrSessionRevoked) {
			return ctx, Errorf(CodeReenroll, "接入身份已失效，需要在后台生成新令牌重新接入")
		}
		plog.From(ctx).Error("校验节点身份失败", zap.Error(err))
		return ctx, Errorf(CodeUnavailable, "暂时无法校验身份")
	}
	ctx = WithServerID(ctx, id)
	ctx = WithInstanceID(ctx, instanceID)
	ctx = WithCertSerial(ctx, leaf.SerialNumber)
	ctx = plog.With(ctx, plog.From(ctx).With(zap.String("server_id", id.String())))
	return ctx, nil
}
