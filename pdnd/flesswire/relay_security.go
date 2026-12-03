package flesswire

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
)

const relayALPN = "pandora-fless-owner/1"

var errRelay = errors.New("fless owner链路失败")

// RelaySecurity 只用于自有入口与owner之间的内部链，不复用用户UUID或REALITY密钥。
// CA链校验与显式叶证书摘要白名单同时成立才接受，不能让同CA的其它节点冒充入口。
type RelaySecurity struct {
	Certificate tls.Certificate
	PeerCA      *x509.CertPool
	PeerPins    [][32]byte
	ServerName  string
}

func relayTLSConfig(security RelaySecurity, server bool) (*tls.Config, error) {
	if len(security.Certificate.Certificate) == 0 || security.Certificate.PrivateKey == nil || security.PeerCA == nil || len(security.PeerPins) == 0 || len(security.PeerPins) > 4 || (!server && security.ServerName == "") {
		return nil, errRelay
	}
	pins := append([][32]byte(nil), security.PeerPins...)
	for _, pin := range pins {
		if pin == [32]byte{} {
			return nil, errRelay
		}
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{security.Certificate},
		NextProtos: []string{relayALPN}, SessionTicketsDisabled: true}
	if server {
		cfg.ClientAuth, cfg.ClientCAs = tls.RequireAndVerifyClientCert, security.PeerCA.Clone()
	} else {
		cfg.RootCAs, cfg.ServerName = security.PeerCA.Clone(), security.ServerName
	}
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || state.NegotiatedProtocol != relayALPN {
			return errRelay
		}
		actual := sha256.Sum256(state.PeerCertificates[0].Raw)
		matched := 0
		for _, pin := range pins {
			matched |= subtle.ConstantTimeCompare(actual[:], pin[:])
		}
		if matched != 1 {
			return errRelay
		}
		return nil
	}
	return cfg, nil
}
