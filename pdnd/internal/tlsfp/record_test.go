package tlsfp

// ParseRecord 解析一条完整的 TLS 记录（5 字节头 + 记录体），要求它装下整个 ClientHello。
// 数据比记录声明的短返回 ErrShort；ClientHello 比记录体长（跨记录）返回 ErrFragmented。
// 生产里 REALITY 与标准库都直接给出握手消息（ParseHandshake / FromClientHelloInfo），记录层只有测试向量在走。
func ParseRecord(b []byte) (*Hello, error) {
	if len(b) < recordHeaderLen {
		return nil, ErrShort
	}
	if b[0] != 0x16 || b[1] != 0x03 {
		return nil, ErrNotHandshake
	}
	n := int(b[3])<<8 | int(b[4])
	if n == 0 || n > maxRecord {
		return nil, ErrMalformed
	}
	if len(b) < recordHeaderLen+n {
		return nil, ErrShort
	}
	return parseHandshake(b[recordHeaderLen:recordHeaderLen+n], true)
}
