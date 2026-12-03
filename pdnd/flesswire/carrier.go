// Package flesswire 提供 Fless 两端共享的承载与会话契约。
package flesswire

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const carrierLineLimit = 4096

var errCarrier = errors.New("fless 承载握手失败")

// ClientCarrier 在已认证的 REALITY 连接内协商承载，不负责用户身份认证。
func ClientCarrier(ctx context.Context, conn net.Conn, carrier string) (net.Conn, error) {
	return carrierHandshake(ctx, conn, carrier, true)
}

// ServerCarrier 与客户端共享承载解析，返回值保留已缓冲的会话字节。
func ServerCarrier(ctx context.Context, conn net.Conn, carrier string) (net.Conn, error) {
	return carrierHandshake(ctx, conn, carrier, false)
}

func carrierHandshake(ctx context.Context, conn net.Conn, carrier string, client bool) (net.Conn, error) {
	if ctx == nil || conn == nil || (carrier != "direct" && carrier != "ftps" && carrier != "webdav") {
		return nil, errCarrier
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if carrier == "direct" {
		return conn, nil
	}
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errCarrier
	}
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.Close(); close(canceled) })
	reader := bufio.NewReaderSize(conn, carrierLineLimit)
	var err error
	if carrier == "ftps" {
		err = ftpHandshake(conn, reader, client)
	} else {
		err = webdavHandshake(conn, reader, client)
	}
	if !stop() {
		<-canceled
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, errCarrier
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, errCarrier
	}
	return &carrierConn{Conn: conn, reader: reader}, nil
}

type carrierConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *carrierConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c *carrierConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.New("fless 底层连接不支持半关闭")
}

func carrierLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > carrierLineLimit || len(line) < 2 || line[len(line)-2] != '\r' {
		return "", errCarrier
	}
	return string(line[:len(line)-2]), nil
}

// FTP 是私有承载外壳，不声称实现完整标准 FTP 数据通道；实际用户认证留给内层。
func ftpHandshake(conn net.Conn, reader *bufio.Reader, client bool) error {
	commands := []string{"USER anonymous", "PASS anonymous", "PBSZ 0", "PROT P"}
	responses := []string{"331 Password required", "230 User logged in", "200 PBSZ=0", "200 Protection set to Private"}
	if client {
		line, err := carrierLine(reader)
		if err != nil || line != "220 Service ready" {
			return errCarrier
		}
	} else if _, err := io.WriteString(conn, "220 Service ready\r\n"); err != nil {
		return err
	}
	for i, command := range commands {
		if client {
			if _, err := io.WriteString(conn, command+"\r\n"); err != nil {
				return err
			}
			line, err := carrierLine(reader)
			if err != nil || line != responses[i] {
				return errCarrier
			}
		} else {
			line, err := carrierLine(reader)
			if err != nil || line != command {
				return errCarrier
			}
			if _, err := io.WriteString(conn, responses[i]+"\r\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

// 每行与总头部均有界；完整头部交给标准 HTTP 解析器，不让缓冲读越过隧道边界。
func carrierHeader(reader *bufio.Reader) (string, error) {
	var header strings.Builder
	for {
		line, err := carrierLine(reader)
		if err != nil || header.Len()+len(line)+2 > 4*carrierLineLimit {
			return "", errCarrier
		}
		header.WriteString(line)
		header.WriteString("\r\n")
		if line == "" {
			return header.String(), nil
		}
	}
}

func webdavHandshake(conn net.Conn, reader *bufio.Reader, client bool) error {
	if client {
		if _, err := io.WriteString(conn, "OPTIONS /webdav/ HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n"); err != nil {
			return err
		}
		header, err := carrierHeader(reader)
		if err != nil {
			return err
		}
		response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(header)), nil)
		if err != nil {
			return errCarrier
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent || response.Header.Get("DAV") != "1" || response.ContentLength != 0 || len(response.TransferEncoding) != 0 {
			return errCarrier
		}
		if _, err := io.WriteString(conn, "CONNECT /webdav/ HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n"); err != nil {
			return err
		}
		header, err = carrierHeader(reader)
		if err != nil {
			return err
		}
		response, err = http.ReadResponse(bufio.NewReader(strings.NewReader(header)), &http.Request{Method: http.MethodConnect})
		if err != nil {
			return errCarrier
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || len(response.TransferEncoding) != 0 || response.ContentLength > 0 {
			return errCarrier
		}
		return nil
	}
	for _, method := range []string{http.MethodOptions, http.MethodConnect} {
		header, err := carrierHeader(reader)
		if err != nil {
			return err
		}
		request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(header)))
		if err != nil {
			return errCarrier
		}
		_ = request.Body.Close()
		path := request.URL.Path
		if method == http.MethodConnect {
			path = request.RequestURI
		}
		if request.Method != method || path != "/webdav/" || request.ProtoMajor != 1 || request.ProtoMinor != 1 || request.ContentLength > 0 || len(request.TransferEncoding) != 0 {
			return errCarrier
		}
		response := "HTTP/1.1 204 No Content\r\nDAV: 1\r\nContent-Length: 0\r\n\r\n"
		if method == http.MethodConnect {
			response = "HTTP/1.1 200 Connection Established\r\n\r\n"
		}
		if _, err := io.WriteString(conn, response); err != nil {
			return err
		}
	}
	return nil
}
