package kernel

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
)

// UoT（sing 的 UDP over TCP）服务端：一条已认证的流上按帧收发 UDP 包。
//
// 帧格式（sing common/uot）：v1 与 v2 的非 connect 模式每帧是 [地址][长度 u16][负载]；v2 在第一帧之前有
// 请求头 [isConnect u8][目标]，connect 模式之后每帧只有 [长度][负载]，目标固定是请求头里那个。
//
// 不用 sing 的 uot.NewServerConn：它在交给 PacketConn 之前先用 net.ResolveUDPAddr 把域名目标解析成 IP，
// 分流层拿不到域名，按域名拦截、按域名选出站都不生效；一个域名解析失败时它跳过还没读的长度与负载接着读，
// 整条流错帧断开；它的 16 KiB 缓冲装不下的包让流悄悄结束。这里自己读帧：目标原样（保留域名）交给
// uotRoutedPacketConn，先分流、再解析、再过私网拦截，与普通 TCP、UDP 一致；一帧整个读完再决定这个包丢不丢，
// 流不会错位。

// 三个期限是原子量：测试改它们时，前面用例留下的流可能还在读。
var (
	// uotRequestTimeout 是 v2 请求头最多等多久（同各协议握手阶段的 requestHeaderTimeout，10 秒）。测试缩短它。
	uotRequestTimeout atomic.Int64
	// uotIdleTimeout：客户端多久没有上行就关整条流（下行不续期），与原生 SS UDP 会话、UoT 单个目标同为 5 分钟。测试缩短它。
	uotIdleTimeout atomic.Int64
	// uotDeviceIdleTimeout：客户端多久没有上行就先让出在线设备名额，再有上行时重新占，与原生 SS UDP 同为 60 秒。测试缩短它。
	uotDeviceIdleTimeout atomic.Int64
)

func init() {
	uotRequestTimeout.Store(int64(requestHeaderTimeout(0)))
	uotIdleTimeout.Store(int64(5 * time.Minute))
	uotDeviceIdleTimeout.Store(int64(60 * time.Second))
}

// isUOTDestination 报告客户端请求的目标是不是 sing UoT 的魔术地址（v2 或旧版 v1）。
func isUOTDestination(host string) bool {
	return host == uot.MagicAddress || host == uot.LegacyMagicAddress
}

// uotStreamEnv 是一条 UoT 流所在入站给的上下文（AnyTLS 子流、Shadowsocks 连接、Fless / Fraw 子流共用）。
type uotStreamEnv struct {
	protocol string
	plane    DataPlane
	quota    *udpSessionQuota
	limiters *core.SpeedLimiters
	// device 是这条流占着的在线设备（调用方 enter 成功后建）；nil 表示设备由外层管，这里不动。
	device *streamDevice
	// report 把丢包原因交给入站的观测链（按入站、阶段、分类限频）。
	report func(error)
}

// serveUOT 把一条已鉴权的 UoT 流桥到按包路由的 UDP，直到客户端关流、空闲回收或出错。version2 为假时是旧版 v1
// （没有请求头）。meta 由调用方填好来源与用户。正常收尾（客户端关流、空闲回收）返回 nil，坏帧、截断返回带分类的错误。
func serveUOT(ctx context.Context, conn net.Conn, version2 bool, meta route.Meta, user core.User, sess *userSession, env uotStreamEnv) error {
	var request *uot.Request
	if version2 {
		var err error
		if request, err = readUOTRequest(conn); err != nil {
			return err
		}
		if !request.Destination.IsValid() || request.Destination.Port == 0 {
			return base.MarkConnError(base.ConnErrProtocol, fmt.Errorf("invalid %s UoT request", env.protocol))
		}
	}
	return relayUOT(ctx, conn, request, meta, user, sess, env)
}

// readUOTRequest 读 v2 请求头，最多等 uotRequestTimeout：到点关掉连接（不依赖流支持读截止，关闭能打断任何读）。
func readUOTRequest(conn net.Conn) (*uot.Request, error) {
	timeout := time.Duration(uotRequestTimeout.Load())
	timer := time.AfterFunc(timeout, func() { _ = conn.Close() })
	request, err := uot.ReadRequest(conn)
	if !timer.Stop() {
		return nil, base.MarkConnError(base.ConnErrTimeout, fmt.Errorf("UoT request header not received within %v", timeout))
	}
	if err != nil {
		return nil, uotFrameError(err, false)
	}
	return request, nil
}

// uotRelay 是一条 UoT 流的两个方向。
type uotRelay struct {
	conn    net.Conn
	routed  *uotRoutedPacketConn
	sess    *userSession
	device  *streamDevice
	proto   string
	connect bool
	target  M.Socksaddr // connect 模式的固定目标
	lastUp  atomic.Int64
	idled   atomic.Bool
}

// relayUOT 在已读完请求头（v1 为 nil）的流上收发 UDP 帧，直到一方结束；两个方向都收完才返回。
func relayUOT(ctx context.Context, conn net.Conn, request *uot.Request, meta route.Meta, user core.User, sess *userSession, env uotStreamEnv) error {
	meta.Network = "udp"
	routed := newUOTRoutedPacketConn(ctx, env.plane, meta, uotUDPLimits{
		quota: env.quota, userID: user.ID, limiter: env.limiters.For(user),
		bill: func(n int64) { sess.up().Add(n) },
		onDrop: func(err error) {
			if errors.Is(err, errUOTTargetLimit) {
				err = udpSessionLimitError(env.protocol)
			}
			env.report(err)
		},
	})
	defer routed.Close()
	r := &uotRelay{conn: conn, routed: routed, sess: sess, device: env.device, proto: env.protocol}
	if request != nil && request.IsConnect {
		r.connect, r.target = true, request.Destination
	}
	r.lastUp.Store(time.Now().UnixNano())
	stopReap := make(chan struct{})
	go r.reapIdle(stopReap)
	downErr := make(chan error, 1)
	go func() { downErr <- r.downlink() }()
	upErr := r.uplink()
	close(stopReap)
	// 上行结束（客户端关流、坏帧、被回收）就结束整个 UDP 会话：关流叫醒下行的写，关 routed 叫醒下行的读。
	_ = conn.Close()
	_ = routed.Close()
	dErr := <-downErr
	switch {
	case r.idled.Load():
		return nil
	case upErr != nil && !closedLocally(upErr):
		return upErr
	case dErr != nil && !closedLocally(dErr):
		return dErr
	}
	return nil
}

// closedLocally 报告错误是不是这边自己关了连接（另一个方向先结束）：这是收尾，不是失败。
func closedLocally(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

// frameReader 记一帧里已经读了多少字节：帧开头就读到 EOF 是客户端正常关流，读到一半断了是截断。
type frameReader struct {
	r io.Reader
	n int
}

func (f *frameReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	f.n += n
	return n, err
}

// uotFrameError 把读帧的错误归类：帧开头（一个字节都没读到）就结束返回 nil，这是客户端关流（有的承载流此时报
// ErrUnexpectedEOF，如 Fraw）；帧读到一半结束是截断；不认识的地址族是协议错误；别的（连接被重置、被关）
// 原样交给观测链按类型分类。
func uotFrameError(err error, atStart bool) error {
	eof := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	switch {
	case eof && atStart:
		return nil
	case eof:
		return base.MarkConnError(base.ConnErrTruncated, fmt.Errorf("UoT frame truncated: %w", err))
	case closedLocally(err):
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return err
	}
	return base.MarkConnError(base.ConnErrProtocol, fmt.Errorf("bad UoT frame: %w", err))
}

func (r *uotRelay) uplink() error {
	in := &frameReader{r: r.conn}
	var payload []byte
	for {
		in.n = 0
		destination := r.target
		if !r.connect {
			var err error
			if destination, err = uot.AddrParser.ReadAddrPort(in); err != nil {
				return uotFrameError(err, in.n == 0)
			}
		}
		var size [2]byte
		if _, err := io.ReadFull(in, size[:]); err != nil {
			return uotFrameError(err, in.n == 0)
		}
		n := int(binary.BigEndian.Uint16(size[:]))
		payload = slices.Grow(payload[:0], n)[:n]
		if _, err := io.ReadFull(in, payload); err != nil {
			return uotFrameError(err, false)
		}
		r.lastUp.Store(time.Now().UnixNano())
		if !r.device.hold() {
			return base.DeviceLimitError(r.proto)
		}
		// 目标原样交出（域名保留）：分流、解析、私网拦截在 routed 里。发不出去（被拦、解析失败、名额用完）只丢
		// 这一个包、经 onDrop 上报，返回 0。流量按 UDP 负载记，帧头不算。
		if written, _ := r.routed.WriteTo(payload, destination); written > 0 {
			r.sess.up().Add(int64(written))
		}
	}
}

func (r *uotRelay) downlink() error {
	var frame bytes.Buffer
	for {
		d, err := r.routed.next()
		if err != nil {
			return err
		}
		r.sess.down().Add(int64(len(d.payload)))
		frame.Reset()
		if !r.connect {
			if err := uot.AddrParser.WriteAddrPort(&frame, M.SocksaddrFromNet(d.addr).Unwrap()); err != nil {
				return err
			}
		}
		_ = binary.Write(&frame, binary.BigEndian, uint16(len(d.payload)))
		frame.Write(d.payload)
		if _, err := r.conn.Write(frame.Bytes()); err != nil {
			// 叫醒阻塞在读上的上行，整条流收尾。
			_ = r.conn.Close()
			return err
		}
	}
}

// stillIdle 是上行是否已空闲满 d（按 lastUp 现查）；让出设备前在设备的锁里再问一次。
func (r *uotRelay) stillIdle(d time.Duration) bool {
	return time.Since(time.Unix(0, r.lastUp.Load())) >= d
}

// reapIdle 按上行空闲回收：满 uotDeviceIdleTimeout 先让出在线设备，满 uotIdleTimeout 关整条流。关流打断两个方向
// 在流上的读写；同时关 routed，取消上行在等的用户限速令牌与域名解析、关掉各目标的上游 socket，否则上行卡在
// 等令牌时 relayUOT 要等它等完才返回，goroutine、上游与设备名额都留着。
func (r *uotRelay) reapIdle(stop <-chan struct{}) {
	idleTimeout, deviceIdle := time.Duration(uotIdleTimeout.Load()), time.Duration(uotDeviceIdleTimeout.Load())
	ticker := time.NewTicker(min(idleTimeout, deviceIdle) / 4)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-ticker.C:
			idle := now.Sub(time.Unix(0, r.lastUp.Load()))
			if idle >= deviceIdle {
				// 在设备的锁里按 lastUp 再查一次：两步之间来了上行（它先记 lastUp 再 hold），就不让出正在用的设备。
				r.device.releaseIdle(func() bool { return r.stillIdle(deviceIdle) })
			}
			if idle >= idleTimeout {
				r.idled.Store(true)
				_ = r.conn.Close()
				_ = r.routed.Close()
				return
			}
		}
	}
}
