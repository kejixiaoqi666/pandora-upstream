package httpstream

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type grpcDuplexConn struct {
	ctx     context.Context
	body    io.ReadCloser
	writer  http.ResponseWriter
	readMu  sync.Mutex
	writeMu sync.Mutex
	pending []byte
	// pendingBuf 非空时 pending 指向池里借来的帧缓冲，取完即还（frame_pool.go）。
	pendingBuf *[]byte
	maxFrame   uint32
	encoding   string
}

func NewGRPCDuplexConnWithEncoding(ctx context.Context, body io.ReadCloser, writer http.ResponseWriter, maxFrame uint32, encoding string) net.Conn {
	return &grpcDuplexConn{ctx: ctx, body: body, writer: writer, maxFrame: maxFrame, encoding: strings.ToLower(strings.TrimSpace(encoding))}
}

func (c *grpcDuplexConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.pending) == 0 {
		select {
		case <-c.ctx.Done():
			return 0, c.ctx.Err()
		default:
		}
		var header [5]byte
		if _, err := io.ReadFull(c.body, header[:]); err != nil {
			return 0, err
		}
		length := binary.BigEndian.Uint32(header[1:])
		if length > c.maxFrame {
			return 0, fmt.Errorf("grpc message exceeds %d bytes", c.maxFrame)
		}
		bp, frame := base.GetFrameBuf(int(length))
		if _, err := io.ReadFull(c.body, frame); err != nil {
			base.PutFrameBuf(bp)
			c.pending = nil
			return 0, err
		}
		if header[0] == 0 {
			payload, aliased, err := DecodeGunHunkAliased(frame)
			if err != nil {
				base.PutFrameBuf(bp)
				return 0, err
			}
			c.pending = payload
			// 单个 Hunk 时 payload 就是 frame 的切片，留着缓冲到取完；多 Hunk 已拷出。
			if aliased {
				c.pendingBuf = bp
			} else {
				base.PutFrameBuf(bp)
			}
			continue
		}
		if header[0] != 1 || c.encoding != "gzip" {
			base.PutFrameBuf(bp)
			return 0, fmt.Errorf("grpc compressed message encoding %q is unsupported", c.encoding)
		}
		reader, err := gzip.NewReader(bytes.NewReader(frame))
		if err != nil {
			base.PutFrameBuf(bp)
			return 0, fmt.Errorf("grpc gzip message: %w", err)
		}
		decoded, readErr := io.ReadAll(io.LimitReader(reader, int64(c.maxFrame)+1))
		closeErr := reader.Close()
		base.PutFrameBuf(bp) // 解压结果是新分配的，压缩帧用完即还
		if readErr != nil {
			return 0, fmt.Errorf("grpc gzip message: %w", readErr)
		}
		if closeErr != nil {
			return 0, fmt.Errorf("grpc gzip message: %w", closeErr)
		}
		if uint64(len(decoded)) > uint64(c.maxFrame) {
			return 0, fmt.Errorf("grpc decompressed message exceeds %d bytes", c.maxFrame)
		}
		payload, err := DecodeGunHunk(decoded)
		if err != nil {
			return 0, err
		}
		c.pending = payload
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	if len(c.pending) == 0 && c.pendingBuf != nil {
		base.PutFrameBuf(c.pendingBuf)
		c.pendingBuf, c.pending = nil, nil
	}
	return n, nil
}

func (c *grpcDuplexConn) Write(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
	}
	if uint64(len(p)) > uint64(c.maxFrame) {
		return 0, fmt.Errorf("grpc message exceeds %d bytes", c.maxFrame)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	// gRPC 消息头（压缩标志 + 长度）之后是 gun 的 Hunk：字段 1、长度定界
	var hunkHeader [1 + binary.MaxVarintLen64]byte
	hunkHeader[0] = GunHunkTag
	hunkLen := 1 + binary.PutUvarint(hunkHeader[1:], uint64(len(p)))
	overhead := 5 + hunkLen
	bp, frame := base.GetFrameBuf(overhead + len(p))
	defer base.PutFrameBuf(bp)
	frame[0] = 0 // 未压缩
	binary.BigEndian.PutUint32(frame[1:5], uint32(hunkLen+len(p)))
	copy(frame[5:], hunkHeader[:hunkLen])
	copy(frame[overhead:], p)
	n, err := c.writer.Write(frame)
	if flusher, ok := c.writer.(http.Flusher); ok {
		flusher.Flush()
	}
	if n < overhead {
		return 0, err
	}
	return n - overhead, err
}

// GunHunkTag 是 protobuf 字段 1、wire type 2（长度定界）的键：Hunk.data 与
// MultiHunk.data 都是它。
// GunHunkTag 等导出名同时供内核里的协议集成测试按线格式构造客户端帧用。
const GunHunkTag = 0x0a

// DecodeGunHunk 从一条 gRPC 消息里取出 gun 传输的数据。
//
// Xray / V2Ray 定义的 gun 传输（sing-box、mihomo 的 gRPC 都按它实现）每条 gRPC
// 消息是 protobuf 的 Hunk{bytes data = 1}，TunMulti 是 MultiHunk{repeated bytes
// data = 1}——两者的线格式都是若干个「0x0a + varint 长度 + 数据」。以前这里把
// 消息体当裸数据，任何标准客户端连上来，协议层读到的第一个字节都是 0x0a：
// VLESS 报版本无效、Trojan 报口令格式错、VMess 认证失败。
func DecodeGunHunk(message []byte) ([]byte, error) {
	out, _, err := DecodeGunHunkAliased(message)
	return out, err
}

// DecodeGunHunkAliased 同 DecodeGunHunk，并报告结果是否就是 message 的切片
// （单个 Hunk）——是的话调用方在取完之前不能回收 message 的缓冲。
func DecodeGunHunkAliased(message []byte) ([]byte, bool, error) {
	var out []byte
	for first := true; len(message) > 0; first = false {
		if message[0] != GunHunkTag {
			return nil, false, fmt.Errorf("grpc gun message has unexpected field tag 0x%02x", message[0])
		}
		length, n := binary.Uvarint(message[1:])
		if n <= 0 || length > uint64(len(message)-1-n) {
			return nil, false, fmt.Errorf("grpc gun hunk length is invalid")
		}
		start := 1 + n
		chunk := message[start : start+int(length)]
		message = message[start+int(length):]
		if first && len(message) == 0 {
			// 常见情形：一条消息一个 Hunk，直接用切片，不复制
			return chunk, true, nil
		}
		out = append(out, chunk...)
	}
	return out, false, nil
}

func (c *grpcDuplexConn) Close() error                     { return c.body.Close() }
func (c *grpcDuplexConn) LocalAddr() net.Addr              { return streamAddr("pandora-grpc") }
func (c *grpcDuplexConn) RemoteAddr() net.Addr             { return streamAddr("grpc-client") }
func (c *grpcDuplexConn) SetDeadline(time.Time) error      { return nil }
func (c *grpcDuplexConn) SetReadDeadline(time.Time) error  { return nil }
func (c *grpcDuplexConn) SetWriteDeadline(time.Time) error { return nil }

func ParseGRPCPath(raw map[string]any) (string, string, error) {
	path := strings.TrimSpace(base.RawString(raw, "grpc_path"))
	service := strings.TrimSpace(base.RawString(raw, "grpc_service_name"))
	if path == "" {
		if service == "" {
			service = "GunService"
		}
		path = "/" + strings.Trim(service, "/") + "/Tun"
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n") || len(path) > 512 {
		return "", "", fmt.Errorf("grpc path is invalid")
	}
	host := strings.TrimSpace(base.RawString(raw, "host"))
	if strings.ContainsAny(host, "\r\n") {
		return "", "", fmt.Errorf("grpc host contains control characters")
	}
	return path, host, nil
}

// GRPCHandler 返回 gRPC（gun）承载的 http.Handler，:authority 只认 host。
func GRPCHandler(path, host string, maxFrame uint32, onConn func(context.Context, net.Conn)) http.Handler {
	return GRPCHostsHandler(path, []string{host}, maxFrame, onConn)
}

// GRPCHostsHandler 同 GRPCHandler，但 :authority 可以是几个名字之一
// （hosts 里有空串表示不检查）。VLESS REALITY 用它：标准客户端（sing-box、
// mihomo、Xray）把 REALITY 的 server name 当 :authority 发，而那个名字已经由
// REALITY 握手对照 server_names 校验过。
func GRPCHostsHandler(path string, hosts []string, maxFrame uint32, onConn func(context.Context, net.Conn)) http.Handler {
	if onConn == nil {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		contentType := strings.ToLower(req.Header.Get("Content-Type"))
		if req.Method != http.MethodPost || req.URL == nil || req.URL.Path != path || !base.RequestHostMatchesAny(req.Host, hosts) || !strings.HasPrefix(contentType, "application/grpc") {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "grpc-status")
		encoding := strings.ToLower(strings.TrimSpace(req.Header.Get("grpc-encoding")))
		if encoding != "" && encoding != "identity" && encoding != "gzip" {
			http.Error(w, "unsupported grpc encoding", http.StatusUnsupportedMediaType)
			return
		}
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		onConn(req.Context(), NewGRPCDuplexConnWithEncoding(req.Context(), req.Body, w, maxFrame, encoding))
		w.Header().Set("grpc-status", "0")
	})
}

// streamAddr 是 gRPC 流的占位地址（net.Addr），只用于日志与统计。
type streamAddr string

func (a streamAddr) Network() string { return "xhttp" }
func (a streamAddr) String() string  { return string(a) }
