package hysteria2

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/quic-go/quicvarint"
	"github.com/sagernet/sing/common/auth"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/canceler"
	M "github.com/sagernet/sing/common/metadata"
)

// HY3 masque 模式（Pandora 改动，上游没有）：同一个 HTTP/3 监听上接标准 RFC 9298
// CONNECT-UDP。凭据走 Proxy-Authorization（Bearer 口令，或 Basic 的口令部分），查的
// 是 hy2 同一张用户表；认证不过、请求不合法一律交伪装站，不暴露代理特征。
//
// 一条 QUIC 连接上的 DATAGRAM 只能有一个读者：hy2 的 loopMessages 读裸数据报，http3
// 在对端声明 H3_DATAGRAM 后自己起协程读并按流分发。所以连接级互斥：masque 认证的
// 连接置 authenticated + masque，之后的 hy2 /auth 走「已认证」分支、不再起
// loopMessages；已经 hy2 认证的连接不接 CONNECT-UDP。

// MASQUEMode 是 masque 的开关。
type MASQUEMode uint8

const (
	// MASQUEOff 只接 hy2 / HY3（缺省，HY3 的 turbo）。
	MASQUEOff MASQUEMode = iota
	// MASQUEOnly 只接 CONNECT-UDP，hy2 认证按伪装站处理。
	MASQUEOnly
	// MASQUEAuto 两种都接。
	MASQUEAuto
)

// masqueSettingsTimeout 是等对端 SETTINGS 的上限：对端没声明 H3_DATAGRAM 就收不到
// 数据报，CONNECT-UDP 没法用。
const masqueSettingsTimeout = 3 * time.Second

func (s *Service[U]) masqueDatagrams() bool {
	return s.masqueMode != MASQUEOff && !s.udpDisabled
}

func (s *serverSession[U]) serveMASQUE(w http.ResponseWriter, r *http.Request) {
	target, err := hy3wire.ParseMASQUETarget(r.URL.EscapedPath())
	streamer, ok := w.(http3.HTTPStreamer)
	if err != nil || !ok || s.udpDisabled || !peerDatagrams(w) {
		s.masqueradeHandler.ServeHTTP(w, r)
		return
	}
	user, ok := s.masqueUser(r.Header.Get("Proxy-Authorization"))
	if !ok || !s.bindMASQUEUser(user) {
		s.masqueradeHandler.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Capsule-Protocol", "?1")
	w.WriteHeader(http.StatusOK)
	str := streamer.HTTPStream()
	ctx := auth.ContextWithUser(s.ctx, user)
	conn := newMASQUEConn(ctx, str, s.quicConn.LocalAddr(), M.ParseSocksaddrHostPort(target.Host, target.Port))
	// 流上只有胶囊（本实现不用）；读到流结束或出错就收尾这个会话。
	// 读这条流时 http3 会把 DATA 之后的 HEADERS 当 trailer 解码，只按压缩长度（缺省
	// MaxHeaderBytes 1MB）设限、不限解码后大小（GHSA-vvgj-x9jq-8cj9，sagernet/quic-go
	// 的 v0.59 线没有修复）。这里只能在解完之后看到它：读到 trailer 就丢掉，并按
	// RFC 9114 4.4（CONNECT 之后只许 DATA）当连接错误以 H3_FRAME_UNEXPECTED 关掉整条
	// 连接，攻击方每批流都要重新握手。解码那一下的峰值挡不住：审查实测 16 条流各带
	// 1MB 的 trailer，HeapInuse 峰值涨约 1.9GB。HY3 放开之前要先补上解码上限（见
	// pdnd-forks 规则文件 hysteria2 一条）。先清掉请求头声明的 Trailer，之后非空只能
	// 是真解出来的 trailer（解码在 Read 里，与这里同一个协程）。
	r.Trailer = nil
	go func() {
		_, err := io.Copy(io.Discard, &masqueTrailerGuard{str: str, req: r})
		_ = conn.Close()
		if errors.Is(err, errMASQUETrailer) {
			_ = s.quicConn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeFrameUnexpected), "")
		}
	}()
	newCtx, newConn := canceler.NewPacketConn(conn.ctx, conn, s.udpTimeout)
	go s.handler.NewPacketConnectionEx(newCtx, newConn, M.SocksaddrFromNet(s.quicConn.RemoteAddr()).Unwrap(), conn.dest, nil)
}

// errMASQUETrailer：CONNECT-UDP 流上读到了 trailer（HEADERS 帧）。
var errMASQUETrailer = errors.New("masque: HEADERS frame after CONNECT-UDP")

// masqueTrailerGuard 读 CONNECT-UDP 的流，读到 trailer 时丢掉它并报 errMASQUETrailer（Pandora 改动）。
type masqueTrailerGuard struct {
	str *http3.Stream
	req *http.Request
}

func (g *masqueTrailerGuard) Read(p []byte) (int, error) {
	n, err := g.str.Read(p)
	if g.req.Trailer != nil {
		g.req.Trailer = nil
		return n, errMASQUETrailer
	}
	return n, err
}

// bindMASQUEUser 在 connAccess 内把连接认作 masque：未认证的连接记下用户；已是 masque
// 的连接只认同一用户；hy2 认证过的连接拒绝（它的 loopMessages 在读数据报）。
func (s *serverSession[U]) bindMASQUEUser(user U) bool {
	s.connAccess.Lock()
	if s.authenticated.Load() {
		defer s.connAccess.Unlock()
		return s.masque && s.authUser == user
	}
	s.authUser = user
	s.masque = true
	s.authenticated.Store(true)
	s.connAccess.Unlock()
	s.notifyFallbackAuthenticated(user)
	return true
}

func (s *serverSession[U]) masqueUser(header string) (U, bool) {
	credential := masqueCredential(header)
	if credential == "" {
		var zero U
		return zero, false
	}
	return s.LookupUser(credential)
}

// masqueCredential 从 Proxy-Authorization 取口令：Bearer 的令牌，或 Basic 的口令部分。
func masqueCredential(header string) string {
	scheme, value, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok {
		return ""
	}
	value = strings.TrimSpace(value)
	switch strings.ToLower(scheme) {
	case "bearer":
		return value
	case "basic":
		raw, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return ""
		}
		_, password, ok := strings.Cut(string(raw), ":")
		if !ok {
			return ""
		}
		return password
	}
	return ""
}

// peerDatagrams 等对端 SETTINGS，返回它是否声明了 H3_DATAGRAM。
func peerDatagrams(w http.ResponseWriter) bool {
	settingser, ok := w.(http3.Settingser)
	if !ok {
		return false
	}
	timer := time.NewTimer(masqueSettingsTimeout)
	defer timer.Stop()
	select {
	case <-settingser.ReceivedSettings():
		return settingser.Settings().EnableDatagrams
	case <-timer.C:
		return false
	}
}

// masqueConn 把一条 CONNECT-UDP 请求流适配成 N.PacketConn：目标固定，数据报是
// Context ID（varint）‖ UDP 载荷，只收发 Context ID 0。
type masqueConn struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	str       *http3.Stream
	local     net.Addr
	dest      M.Socksaddr
	closeOnce sync.Once
}

func newMASQUEConn(ctx context.Context, str *http3.Stream, local net.Addr, dest M.Socksaddr) *masqueConn {
	ctx, cancel := context.WithCancelCause(ctx)
	return &masqueConn{ctx: ctx, cancel: cancel, str: str, local: local, dest: dest}
}

func (c *masqueConn) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	for {
		data, err := c.str.ReceiveDatagram(c.ctx)
		if err != nil {
			return M.Socksaddr{}, err
		}
		contextID, n, err := quicvarint.Parse(data)
		// RFC 9298：不认识的 Context ID 丢弃；放不下的包也丢，不断会话。
		if err != nil || contextID != 0 || len(data)-n > buffer.FreeLen() {
			continue
		}
		_, _ = buffer.Write(data[n:])
		return c.dest, nil
	}
}

// masqueScratch 是没有头部余量时拼 Context ID ‖ 载荷的缓冲。http3 的 SendDatagram
// 返回前已复制，用完即还。不用栈数组：SendDatagram 经接口方法传下去，栈数组会逃逸
// 到堆上，每包多一次分配。
var masqueScratch = sync.Pool{New: func() any { b := make([]byte, 0, 2048); return &b }}

func (c *masqueConn) WritePacket(buffer *buf.Buffer, _ M.Socksaddr) error {
	defer buffer.Release()
	var err error
	if buffer.Start() >= 1 {
		// 用头部余量就地写 Context ID 0。
		buffer.ExtendHeader(1)[0] = 0
		err = c.str.SendDatagram(buffer.Bytes())
	} else {
		// 内核下行（buf.As）不留余量，走这里。
		scratch := masqueScratch.Get().(*[]byte)
		data := append(append((*scratch)[:0], 0), buffer.Bytes()...)
		err = c.str.SendDatagram(data)
		if cap(data) <= 64<<10 {
			*scratch = data[:0]
		}
		masqueScratch.Put(scratch)
	}
	var tooLarge *quic.DatagramTooLargeError
	if errors.As(err, &tooLarge) {
		// 超过路径上单个 DATAGRAM 的上限：照 UDP 语义丢掉，不断会话。
		return nil
	}
	return err
}

// FrontHeadroom 让转发方给 Context ID 留一个字节。
func (c *masqueConn) FrontHeadroom() int { return 1 }

func (c *masqueConn) Close() error {
	c.closeOnce.Do(func() {
		c.cancel(os.ErrClosed)
		c.str.CancelRead(quic.StreamErrorCode(http3.ErrCodeNoError))
		_ = c.str.Close()
	})
	return nil
}

func (c *masqueConn) LocalAddr() net.Addr              { return c.local }
func (c *masqueConn) SetDeadline(time.Time) error      { return os.ErrInvalid }
func (c *masqueConn) SetReadDeadline(time.Time) error  { return os.ErrInvalid }
func (c *masqueConn) SetWriteDeadline(time.Time) error { return os.ErrInvalid }
