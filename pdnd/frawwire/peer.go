package frawwire

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"

	"github.com/aegispanel/nodeagent/internal/udpbatch"
)

const channelProtocol = "pandora-fraw/1"

// ErrFull 表示单个 Peer 的通道数已到上限（64）。仍满足 errors.Is(err, net.ErrClosed)，宿主可据此排队等名额而不是换会话。
var ErrFull = fmt.Errorf("frawwire: 通道数已满: %w", net.ErrClosed)

// PeerOptions 要求宿主显式注入完整网络；生产调用方不能默认绕过 socket 保护。
type PeerOptions struct {
	Network       transport.Net
	AllowIP       func(net.IP) bool
	AllowRemoteIP func(net.IP) bool
	// Handle 只在已认证信令所属的服务端 Peer 上设置。处理完必须关闭通道。
	Handle func(context.Context, net.Conn)
	// Media 为真时走媒体模式（SDP 只有一条 VP8 视频，见 media.go）；两端必须一致，不一致协商失败、不回落。
	Media bool
	// IdleTimeout 大于 0 时，会话建立后通道数（活动、待打开、打开中）连续为 0 这么久就关闭 Peer，
	// 停掉 ICE 保活与 RTCP，让手机无线电能睡下去；0 不回收。客户端按需重建，服务端用来兜住不回收的旧客户端。
	IdleTimeout time.Duration
}

// Peer 拥有一个用户的一条 WebRTC 会话，不拥有其它节点的生命周期。
type Peer struct {
	pc            *webrtc.PeerConnection
	newChannel    func() (*webrtc.DataChannel, error)
	stopTransport func() error
	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	handlerMu     sync.RWMutex
	handler       func(context.Context, net.Conn)
	closed        bool
	channels      map[*channelConn]struct{}
	pending       map[*webrtc.DataChannel]struct{}
	opening       int
	wg            sync.WaitGroup
	closeOnce     sync.Once
	connected     chan struct{}
	connectOnce   sync.Once
	media         *mediaSession
	// 空闲回收：idleTimer 与 idleGen 由 mu 保护，idleGen 让已撤掉的计时器到点后不再生效。
	idleTimeout time.Duration
	idleTimer   *time.Timer
	idleGen     uint64
}

// unnegotiatedTimeout 是新建会话等待连上的时限，到点没连上就关。只有测试改它。
var unnegotiatedTimeout = 15 * time.Second

func NewPeer(parent context.Context, opts PeerOptions) (*Peer, error) {
	if parent == nil || opts.Network == nil || opts.AllowIP == nil || opts.AllowRemoteIP == nil {
		return nil, errSignal
	}
	ctx, cancel := context.WithCancel(parent)
	var se webrtc.SettingEngine
	se.SetNet(udpbatch.Net(opts.Network))
	se.SetIPFilter(opts.AllowIP)
	se.SetRemoteIPFilter(opts.AllowRemoteIP)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.DetachDataChannels()
	se.EnableDataChannelBlockWrite(true)
	se.SetSCTPMaxReceiveBufferSize(1 << 20)
	se.SetSCTPMaxMessageSize(16384)
	se.SetICETimeouts(5*time.Second, 10*time.Second, time.Second)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))
	if opts.Media {
		var err error
		if api, err = newMediaAPI(se); err != nil {
			cancel()
			return nil, errSignal
		}
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		cancel()
		return nil, errSignal
	}
	p := &Peer{pc: pc, ctx: ctx, cancel: cancel, handler: opts.Handle, channels: make(map[*channelConn]struct{}), pending: make(map[*webrtc.DataChannel]struct{}), connected: make(chan struct{}), idleTimeout: opts.IdleTimeout}
	if opts.Media {
		if err := p.setupMedia(); err != nil {
			cancel()
			_ = pc.Close()
			return nil, errSignal
		}
	} else {
		p.newChannel = func() (*webrtc.DataChannel, error) {
			protocol := channelProtocol
			return pc.CreateDataChannel("stream", &webrtc.DataChannelInit{Protocol: &protocol})
		}
		p.stopTransport = pc.Close
		pc.OnDataChannel(func(dc *webrtc.DataChannel) { p.acceptChannel(dc, p.currentHandler()) })
	}
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			p.markConnected()
		}
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			go p.Close()
		}
	})
	go func() { <-ctx.Done(); _ = p.Close() }()
	negotiateTimeout := unnegotiatedTimeout
	go func() {
		timer := time.NewTimer(negotiateTimeout)
		defer timer.Stop()
		select {
		case <-p.connected:
		case <-ctx.Done():
		case <-timer.C:
			_ = p.Close()
		}
	}()
	return p, nil
}

func (p *Peer) description(ctx context.Context, offer bool) (string, error) {
	var d webrtc.SessionDescription
	var err error
	if offer {
		d, err = p.pc.CreateOffer(nil)
	} else {
		d, err = p.pc.CreateAnswer(nil)
	}
	if err != nil {
		return "", errSignal
	}
	done := webrtc.GatheringCompletePromise(p.pc)
	if p.pc.SetLocalDescription(d) != nil {
		return "", errSignal
	}
	select {
	case <-done:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-p.ctx.Done():
		return "", net.ErrClosed
	}
	return p.pc.LocalDescription().SDP, nil
}

// Offer 先创建一个私有协商通道，使 SDP 包含 SCTP；真正的目标通道在认证信令完成后打开。
func (p *Peer) Offer(ctx context.Context) (string, error) {
	if p.media != nil {
		p.media.offerer.Store(true)
		return p.description(ctx, true)
	}
	protocol := channelProtocol
	dc, err := p.pc.CreateDataChannel("control", &webrtc.DataChannelInit{Protocol: &protocol})
	if err != nil {
		return "", errSignal
	}
	dc.OnOpen(func() { _ = dc.Close() })
	return p.description(ctx, true)
}

func (p *Peer) Answer(ctx context.Context, offer string) (string, error) {
	if len(offer) == 0 || len(offer) > maxSignalSDP || !sdpMatchesMode(offer, p.media != nil) {
		return "", errSignal
	}
	if p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}) != nil {
		return "", errSignal
	}
	return p.description(ctx, false)
}

func (p *Peer) ApplyAnswer(answer string) error {
	if len(answer) == 0 || len(answer) > maxSignalSDP || !sdpMatchesMode(answer, p.media != nil) {
		return errSignal
	}
	if p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}) != nil {
		return errSignal
	}
	return nil
}

func (p *Peer) Open(ctx context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.media != nil {
		return p.media.open(ctx)
	}
	// 在调用Pion前预留名额，拒绝请求不能继续向上游历史表追加对象。
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, net.ErrClosed
	}
	if len(p.channels)+len(p.pending)+p.opening >= 64 {
		p.mu.Unlock()
		return nil, ErrFull
	}
	p.opening++
	p.idleCheckLocked()
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()
	dc, err := p.newChannel()
	p.mu.Lock()
	p.opening--
	accepted := err == nil && dc != nil && !p.closed
	if accepted {
		p.pending[dc] = struct{}{}
	}
	p.idleCheckLocked()
	p.mu.Unlock()
	if !accepted {
		if dc != nil {
			_ = dc.Close()
		}
		return nil, errSignal
	}
	dc.OnClose(func() { p.releasePending(dc) })
	defer p.releasePending(dc)
	result := make(chan *channelConn)
	failed := make(chan struct{}, 1)
	dc.OnOpen(func() {
		conn, err := p.detach(dc)
		if err != nil {
			failed <- struct{}{}
			return
		}
		select {
		case result <- conn:
		case <-ctx.Done():
			_ = conn.Close()
		case <-p.ctx.Done():
			_ = conn.Close()
		}
	})
	select {
	case conn := <-result:
		return conn, nil
	case <-failed:
		return nil, errSignal
	case <-ctx.Done():
		_ = dc.Close()
		return nil, ctx.Err()
	case <-p.ctx.Done():
		_ = dc.Close()
		return nil, net.ErrClosed
	}
}

func (p *Peer) currentHandler() func(context.Context, net.Conn) {
	p.handlerMu.RLock()
	defer p.handlerMu.RUnlock()
	return p.handler
}

func (p *Peer) acceptChannel(dc *webrtc.DataChannel, handle func(context.Context, net.Conn)) {
	if handle == nil || dc.Protocol() != channelProtocol || dc.Label() != "stream" || !dc.Ordered() || dc.MaxRetransmits() != nil || dc.MaxPacketLifeTime() != nil {
		_ = dc.Close()
		return
	}
	if !p.reserve(dc) {
		_ = dc.Close()
		return
	}
	dc.OnOpen(func() {
		conn, err := p.detach(dc)
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = conn.Close()
			return
		}
		p.wg.Add(1)
		p.mu.Unlock()
		go func() { defer p.wg.Done(); defer conn.Close(); handle(p.ctx, conn) }()
	})
}

func (p *Peer) reserve(dc *webrtc.DataChannel) bool {
	p.mu.Lock()
	if p.closed || len(p.channels)+len(p.pending)+p.opening >= 64 {
		p.mu.Unlock()
		return false
	}
	p.pending[dc] = struct{}{}
	p.idleCheckLocked()
	p.mu.Unlock()
	dc.OnClose(func() { p.releasePending(dc) })
	return true
}

func (p *Peer) releasePending(dc *webrtc.DataChannel) {
	p.mu.Lock()
	delete(p.pending, dc)
	p.idleCheckLocked()
	p.mu.Unlock()
}

func (p *Peer) detach(dc *webrtc.DataChannel) (*channelConn, error) {
	detached, err := dc.DetachWithDeadline()
	p.mu.Lock()
	defer p.mu.Unlock()
	_, reserved := p.pending[dc]
	delete(p.pending, dc)
	defer p.idleCheckLocked()
	if err != nil || p.closed || !reserved {
		if detached != nil {
			_ = detached.Close()
		}
		return nil, errSignal
	}
	conn := &channelConn{channel: detached, owner: p, local: frawAddress("local"), remote: frawAddress("peer")}
	p.channels[conn] = struct{}{}
	return conn, nil
}

// WaitConnected 仅在 ICE 与 DTLS 实际建立后成功；SDP 交换完成不是会话健康。
func (p *Peer) WaitConnected(ctx context.Context) error {
	select {
	case <-p.connected:
		if p.ctx.Err() != nil {
			return net.ErrClosed
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.ctx.Done():
		return net.ErrClosed
	}
}

// Done 在会话终止时关闭，宿主随后调用 Close 等待处理任务收尾。
func (p *Peer) Done() <-chan struct{} { return p.ctx.Done() }

func (p *Peer) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.stopIdleLocked()
		p.cancel()
		active := make([]*channelConn, 0, len(p.channels))
		for c := range p.channels {
			active = append(active, c)
		}
		p.mu.Unlock()
		for _, c := range active {
			_ = c.Close()
		}
		if p.stopTransport != nil {
			_ = p.stopTransport()
		}
	})
	p.wg.Wait()
	return nil
}

// channelConn 将有消息边界的 DataChannel 转为流；小缓冲读取不能截断丢掉剩余字节。
type channelConn struct {
	channel       datachannel.ReadWriteCloserDeadliner
	owner         *Peer
	readMu        sync.Mutex
	writeMu       sync.Mutex
	buffer        [16384]byte
	remaining     []byte
	local, remote net.Addr
	once          sync.Once
}

func (c *channelConn) Read(b []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	for len(c.remaining) == 0 {
		n, text, err := c.channel.ReadDataChannel(c.buffer[:])
		if err != nil {
			return 0, err
		}
		if text {
			_ = c.Close()
			return 0, errors.New("fraw 拒绝文本数据通道消息")
		}
		c.remaining = c.buffer[:n]
	}
	n := copy(b, c.remaining)
	c.remaining = c.remaining[n:]
	return n, nil
}
func (c *channelConn) Write(b []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	n := 0
	for n < len(b) {
		size := min(16384, len(b)-n)
		written, err := c.channel.Write(b[n : n+size])
		n += written
		if err != nil {
			return n, err
		}
		if written != size {
			return n, errSignal
		}
	}
	return n, nil
}
func (c *channelConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.channel.Close()
		c.owner.mu.Lock()
		delete(c.owner.channels, c)
		c.owner.idleCheckLocked()
		c.owner.mu.Unlock()
	})
	return err
}

// frawHalfCloseFloor：SCTP 最小重传超时 1 秒、连续超时翻倍，一次尾部丢包恢复就能让一个方向停顿
// 超过默认 1 秒的单向收尾，把还在传的下行截断（11-15 跨机浸泡实测 0.06%–0.38%）。5 秒覆盖连续
// 两次超时（1+2 秒）加往返；只对 Fraw 子流生效。
const frawHalfCloseFloor = 5 * time.Second

// HalfCloseFloor 见 core.HalfCloseFloor：经 streamframe.Stream 透传给两端的转发。
func (c *channelConn) HalfCloseFloor() time.Duration { return frawHalfCloseFloor }

func (c *channelConn) LocalAddr() net.Addr                { return c.local }
func (c *channelConn) RemoteAddr() net.Addr               { return c.remote }
func (c *channelConn) SetReadDeadline(t time.Time) error  { return c.channel.SetReadDeadline(t) }
func (c *channelConn) SetWriteDeadline(t time.Time) error { return c.channel.SetWriteDeadline(t) }
func (c *channelConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

type frawAddress string

func (a frawAddress) Network() string { return "fraw" }
func (a frawAddress) String() string  { return string(a) }
