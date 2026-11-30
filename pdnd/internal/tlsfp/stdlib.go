package tlsfp

import "crypto/tls"

// FromClientHelloInfo 用标准库已经解析好的 ClientHelloInfo 还原指纹需要的字段。TLS 入站的握手由 crypto/tls
// 完成、拿不到原始字节，这是在 GetConfigForClient 里得到同一份指纹的办法；结果与 ParseRecord 解析同一个
// ClientHello 的结果一致（stdlib_test.go 对每个客户端预设逐个核对）。
func FromClientHelloInfo(info *tls.ClientHelloInfo) *Hello {
	if info == nil {
		return nil
	}
	h := &Hello{
		Ciphers:    append([]uint16(nil), info.CipherSuites...),
		Extensions: append([]uint16(nil), info.Extensions...),
	}
	for _, e := range info.Extensions {
		if e == extServerName {
			h.HasSNI = true
			break
		}
	}
	for _, s := range info.SignatureSchemes {
		h.SigAlgs = append(h.SigAlgs, uint16(s))
	}
	if len(info.SupportedProtos) > 0 && info.SupportedProtos[0] != "" {
		h.ALPN = []byte(info.SupportedProtos[0])
	}
	for _, v := range info.SupportedVersions {
		if !IsGREASE(v) && v > h.Version {
			h.Version = v
		}
	}
	return h
}
