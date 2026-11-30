package outbound

import (
	"crypto/tls"
	"crypto/x509"
	"errors"

	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	"github.com/sagernet/quic-go"
)

var (
	ErrHY3Auth    = errors.New("hy3 上游认证失败")
	ErrHY3TLS     = errors.New("hy3 上游 TLS 校验或握手失败")
	ErrHY3Connect = errors.New("hy3 上游连接或协议握手失败")
	ErrHY3Target  = errors.New("hy3 目标连接未确认")
)

// 只公开可可靠识别的类别，不携带可能包含身份/地址的底层错误文本。
func safeHY3Error(err error) error {
	if errors.Is(err, hy3client.ErrAuthFailed) {
		return ErrHY3Auth
	}
	var verification *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var transport *quic.TransportError
	if errors.As(err, &verification) || errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		(errors.As(err, &transport) && transport.ErrorCode >= 0x100 && transport.ErrorCode <= 0x1ff) {
		return ErrHY3TLS
	}
	return ErrHY3Connect
}
