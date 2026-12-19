package panel

import (
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// pendingRenew 是一条流上待配对的续期私钥：只在内存里，收到证书后才和证书一起落盘。
type pendingRenew struct {
	key    []byte
	sentAt time.Time
}

// maybeRenew 在证书剩余不到 RenewBefore 且没有在途申请时，生成新私钥并在会话里发 RenewRequest。
// 面板只在 active 证书剩余不到 RenewBefore + 1 天（11 天）时受理续期（service/identity_session.go 的
// renewEarliestRemaining），两边阈值一起改；同一台服务器 1 分钟内不重复签发。
// 在途申请超过 renewTimeoutChecks 个检查周期还没回证书，就丢掉那把私钥重新申请（面板续期时
// 不立刻作废旧证书，重新申请是安全的）。
func (s *Session) maybeRenew(send func(*nodev1.SessionRequest) error, p *pendingRenew) error {
	now := s.o.Now()
	if p.key != nil {
		if now.Sub(p.sentAt) < renewTimeoutChecks*s.o.RenewCheck {
			return nil
		}
		s.log.Warn("续期申请迟迟没有回证书，丢掉待配对私钥重新申请", "申请于", p.sentAt)
		p.key = nil
	}
	notAfter := s.o.Identity.NotAfter()
	if notAfter.Sub(now) >= RenewBefore {
		return nil
	}
	keyPEM, csr, err := newKeyAndCSR(s.o.Identity.ServerID())
	if err != nil {
		s.log.Error("生成续期私钥失败，下次检查再试", "err", err)
		return nil
	}
	if err := send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_Renew{Renew: &nodev1.RenewRequest{CsrDer: csr}}}); err != nil {
		return err
	}
	p.key, p.sentAt = keyPEM, now
	s.log.Info("客户端证书即将到期，已在会话里申请续期", "到期", notAfter)
	return nil
}

// finishRenew 把面板签回的证书与待配对的私钥原子换上；不管装没装上都清掉这把私钥，下次检查再申请。
func (s *Session) finishRenew(c *nodev1.Certificate, p *pendingRenew) {
	key := p.key
	p.key = nil
	if key == nil {
		s.log.Warn("收到没有申请过的证书，忽略")
		return
	}
	if err := s.o.Identity.Replace(c.GetCertChainPem(), c.GetCaBundlePem(), key); err != nil {
		s.log.Error("续期证书装不上，下次检查再申请", "err", err)
		return
	}
	s.log.Info("客户端证书已续期，下次建流使用新证书", "到期", s.o.Identity.NotAfter())
}
