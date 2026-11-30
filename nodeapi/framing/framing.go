// Package framing 是 WebSocket 与 HTTPS 通道上搬运会话消息的帧格式，节点端与面板共用。
//
// 一帧 = 1 字节类型 + 4 字节大端长度 + 载荷（与 gRPC 的 5 字节帧头同形）。类型 0 是一条 protobuf 消息
// （SessionRequest 或 SessionResponse，方向由谁发决定）；类型 1 是结束状态：2 字节大端状态码 + UTF-8 原因，
// 发完它这条流就结束了，对应 gRPC 的 status + trailer。载荷上限 MaxFrame，超过的帧两端都拒收。
package framing

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
)

// MaxFrame 是单帧载荷上限（与 gRPC 缺省的接收上限同量级：ServerConfig 带几百个节点的配置文档也在其下）。
const MaxFrame = 4 << 20

// 帧类型。
const (
	KindMessage byte = 0
	KindStatus  byte = 1
)

// Code 是结束状态码。两端按它决定下一步：Reenroll 停止重连、Unavailable / Overflow / Superseded 退避重连。
// 编号与面板 wire.Code 一一对应，只增不改。
type Code uint16

// 结束状态码。
const (
	CodeUnauthenticated Code = 1
	CodeReenroll        Code = 2
	CodeUnavailable     Code = 3
	CodeInvalidArgument Code = 4
	CodeDeadline        Code = 5
	CodeSuperseded      Code = 6
	CodeOverflow        Code = 7
	CodeCanceled        Code = 8
	CodeInternal        Code = 9
	CodeRateLimited     Code = 10
	CodeEnrollDenied    Code = 11
)

// Status 是对端发来的结束状态；它实现 error，收到它的一方据此结束流。
type Status struct {
	Code   Code
	Reason string
}

func (s *Status) Error() string { return fmt.Sprintf("对端结束流（%d）：%s", s.Code, s.Reason) }

// ErrFrameTooLarge：对端声明的帧长超过 MaxFrame。
var ErrFrameTooLarge = errors.New("帧超过上限")

// ErrBadFrame：帧类型不认识或状态帧载荷不合法。
var ErrBadFrame = errors.New("帧格式不合法")

// WriteMessage 把一条 protobuf 消息写成一帧。
func WriteMessage(w io.Writer, m proto.Message) error {
	b, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	return writeFrame(w, KindMessage, b)
}

// WriteStatus 写结束状态帧。原因截到 1024 字节且保持 UTF-8 完整。
func WriteStatus(w io.Writer, code Code, reason string) error {
	for len(reason) > 1024 || !utf8.ValidString(reason) {
		reason = reason[:len(reason)-1]
	}
	b := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(b, uint16(code))
	copy(b[2:], reason)
	return writeFrame(w, KindStatus, b)
}

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return ErrFrameTooLarge
	}
	hdr := make([]byte, 5, 5+len(payload))
	hdr[0] = kind
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	_, err := w.Write(append(hdr, payload...))
	return err
}

// Read 读一帧。消息帧解进 m 并返回 nil；状态帧返回 *Status（m 不动）；读到一半断开返回 io.ErrUnexpectedEOF，
// 干净的流结束返回 io.EOF。
func Read(r io.Reader, m proto.Message) error {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame {
		return ErrFrameTooLarge
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	switch hdr[0] {
	case KindMessage:
		return proto.Unmarshal(payload, m)
	case KindStatus:
		if len(payload) < 2 || !utf8.Valid(payload[2:]) {
			return ErrBadFrame
		}
		return &Status{Code: Code(binary.BigEndian.Uint16(payload)), Reason: string(payload[2:])}
	default:
		return ErrBadFrame
	}
}
