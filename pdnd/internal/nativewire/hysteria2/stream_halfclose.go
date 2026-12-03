package hysteria2

// CloseWrite 发送 QUIC 流 FIN，保留读取方向。完整 Close 仍打断读写等待。
func (c *serverConn) CloseWrite() error { return c.Stream.Close() }
