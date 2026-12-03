package hy3client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/quicvarint"
)

// HY2 的 TCP 请求（apernet/hysteria core/internal/protocol/proxy.go）：
//
//	请求  0x401 ‖ varint 地址长 ‖ 地址 ‖ varint 填充长 ‖ 填充
//	响应  状态（0 成功）‖ varint 消息长 ‖ 消息 ‖ varint 填充长 ‖ 填充
const (
	frameTypeTCPRequest = 0x401
	maxMessageLength    = 2048
	maxPaddingLength    = 4096
)

// DialTCP 经这条连接开一条到 addr（host:port）的 TCP 代理流。请求立即发出；服务端
// 的响应在第一次 Read 时读（服务端可能等上游有数据才回），拒绝在那时报错。
func (c *Client) DialTCP(ctx context.Context, addr string) (net.Conn, error) {
	return c.dialTCP(ctx, addr, false)
}

// DialTCPConfirmed 等服务端确认目标已连接后返回，供本地 SOCKS5 正确报告成功。
// 对仍采用延迟响应的旧服务端会超时，不静默回退为成功。
func (c *Client) DialTCPConfirmed(ctx context.Context, addr string) (net.Conn, error) {
	return c.dialTCP(ctx, addr, true)
}

func (c *Client) dialTCP(ctx context.Context, addr string, confirm bool) (net.Conn, error) {
	if len(addr) == 0 || len(addr) > maxAddrLength {
		return nil, errors.New("hy3: invalid TCP target length")
	}
	paths := c.livePaths()
	if len(paths) == 0 {
		return nil, net.ErrClosed
	}
	conn := paths[0].conn
	stream, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(handshakeExpiry)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = stream.SetDeadline(deadline)
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = stream.SetDeadline(time.Now()); close(finished) })
	defer func() {
		if !stop() {
			<-finished
		}
		_ = stream.SetDeadline(time.Time{})
	}()
	req := quicvarint.Append(nil, frameTypeTCPRequest)
	req = quicvarint.Append(req, uint64(len(addr)))
	req = append(req, addr...)
	req = quicvarint.Append(req, 0)
	if _, err := stream.Write(req); err != nil {
		stream.CancelRead(0)
		_ = stream.Close()
		return nil, err
	}
	result := &tcpConn{Stream: stream, reader: bufio.NewReader(stream), local: conn.LocalAddr(), remote: conn.RemoteAddr()}
	if confirm {
		if err := readTCPResponse(result.reader); err != nil {
			_ = result.Close()
			return nil, err
		}
		result.responseRead = true
	}
	if err := ctx.Err(); err != nil {
		_ = result.Close()
		return nil, err
	}
	return result, nil
}

func readTCPResponse(r *bufio.Reader) error {
	status, err := r.ReadByte()
	if err != nil {
		return err
	}
	msgLen, err := quicvarint.Read(r)
	if err != nil {
		return err
	}
	if msgLen > maxMessageLength {
		return errors.New("hy3: response message too long")
	}
	msg := make([]byte, msgLen)
	if _, err := io.ReadFull(r, msg); err != nil {
		return err
	}
	padLen, err := quicvarint.Read(r)
	if err != nil {
		return err
	}
	if padLen > maxPaddingLength {
		return errors.New("hy3: response padding too long")
	}
	if _, err := r.Discard(int(padLen)); err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("hy3: remote refused: %s", msg)
	}
	return nil
}

type tcpConn struct {
	*quic.Stream
	reader        *bufio.Reader
	responseRead  bool
	local, remote net.Addr
}

func (c *tcpConn) Read(p []byte) (int, error) {
	if !c.responseRead {
		if err := readTCPResponse(c.reader); err != nil {
			return 0, err
		}
		c.responseRead = true
	}
	return c.reader.Read(p)
}

func (c *tcpConn) LocalAddr() net.Addr  { return c.local }
func (c *tcpConn) RemoteAddr() net.Addr { return c.remote }

// CloseWrite 只发送 FIN，保留下行读取；Close 则中止读写，唤醒背压等待者。
func (c *tcpConn) CloseWrite() error { return c.Stream.Close() }
func (c *tcpConn) Close() error {
	c.CancelRead(0)
	c.CancelWrite(0)
	return nil
}
