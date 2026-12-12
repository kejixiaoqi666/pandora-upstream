package outbound

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"sync"

	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("trojan", newTrojan) }

// trojanOut 拨第三方 Trojan 节点（TLS 或 REALITY 承载）。协议本身很薄，自己实现：
// 请求 = hex(SHA224(密码)) CRLF 命令 地址 CRLF；UDP 每包 = 地址 长度(2) CRLF 负载。
type trojanOut struct {
	instanceIdentity
	tag    string
	server M.Socksaddr
	dialer Dialer
	sec    streamSecurity
	key    [56]byte
}

const (
	trojanCmdTCP = 0x01
	trojanCmdUDP = 0x03
)

var crlf = []byte{'\r', '\n'}

func newTrojan(o Options) (Outbound, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	password := Str(o.Settings, "password")
	if password == "" {
		return nil, fmt.Errorf("出站 %s: 缺少 password", o.Tag)
	}
	sec, err := parseStreamSecurity(o.Settings, true)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	t := &trojanOut{tag: o.Tag, server: server, dialer: o.Dialer, sec: sec}
	sum := sha256.Sum224([]byte(password))
	hex.Encode(t.key[:], sum[:])
	return t, nil
}

func (t *trojanOut) Tag() string  { return t.tag }
func (t *trojanOut) Type() string { return "trojan" }
func (t *trojanOut) Close() error { return nil }

func (t *trojanOut) open(ctx context.Context, cmd byte, dest M.Socksaddr) (net.Conn, error) {
	conn, err := dialSecured(ctx, t.dialer, t.server, t.sec, "Trojan")
	if err != nil {
		return nil, err
	}
	var req bytes.Buffer
	req.Write(t.key[:])
	req.Write(crlf)
	req.WriteByte(cmd)
	if err := M.SocksaddrSerializer.WriteAddrPort(&req, dest); err != nil {
		_ = conn.Close()
		return nil, err
	}
	req.Write(crlf)
	if _, err := conn.Write(req.Bytes()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("发送 Trojan 请求: %w", err)
	}
	return conn, nil
}

func (t *trojanOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	return t.open(ctx, trojanCmdTCP, dest)
}

func (t *trojanOut) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	conn, err := t.open(ctx, trojanCmdUDP, dest)
	if err != nil {
		return nil, err
	}
	return &trojanPacketConn{Conn: conn, reader: bufio.NewReader(conn)}, nil
}

// trojanPacketConn 是 Trojan 流上的 UDP 分帧。
type trojanPacketConn struct {
	net.Conn
	reader  *bufio.Reader
	readMu  sync.Mutex
	writeMu sync.Mutex
}

const trojanMaxPacket = 65535

func (c *trojanPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	addr, err := M.SocksaddrSerializer.ReadAddrPort(c.reader)
	if err != nil {
		return 0, nil, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(c.reader, hdr[:]); err != nil {
		return 0, nil, err
	}
	if hdr[2] != '\r' || hdr[3] != '\n' {
		return 0, nil, fmt.Errorf("trojan UDP 分帧错误")
	}
	size := int(binary.BigEndian.Uint16(hdr[:2]))
	n := size
	if n > len(p) {
		n = len(p)
	}
	if _, err := io.ReadFull(c.reader, p[:n]); err != nil {
		return 0, nil, err
	}
	if size > n { // 调用方缓冲太小：丢掉剩下的，保持分帧对齐（与 UDP 截断语义一致）
		if _, err := c.reader.Discard(size - n); err != nil {
			return 0, nil, err
		}
	}
	return n, addr.UDPAddr(), nil
}

func (c *trojanPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if len(p) > trojanMaxPacket {
		return 0, fmt.Errorf("trojan UDP 包太大")
	}
	dest := M.SocksaddrFromNet(addr)
	var buf bytes.Buffer
	if err := M.SocksaddrSerializer.WriteAddrPort(&buf, dest); err != nil {
		return 0, err
	}
	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(p)))
	buf.Write(size[:])
	buf.Write(crlf)
	buf.Write(p)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.Conn.Write(buf.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *trojanPacketConn) Read(p []byte) (int, error) {
	n, _, err := c.ReadFrom(p)
	return n, err
}
