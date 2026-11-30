package frawwire

import (
	"context"
	"net"
	"sync/atomic"
	"time"

	"github.com/pion/datachannel"
	"github.com/pion/logging"
	"github.com/pion/sctp"
	"github.com/pion/webrtc/v4"
)

// mediaSetupTimeout 是 ICE/DTLS 建好之后等 SCTP 握手的上限；对端只发媒体不建关联时按失败回收。
const mediaSetupTimeout = 15 * time.Second

// mediaSession 是媒体模式下 Peer 的附加状态。assoc 与 nextID 由 Peer.mu 保护。
type mediaSession struct {
	peer    *Peer
	conn    *mediaConn
	offerer atomic.Bool
	remote  atomic.Bool
	ready   chan struct{}
	assoc   *sctp.Association
	nextID  uint16
	logs    logging.LoggerFactory
}

func silentLogs() logging.LoggerFactory {
	f := logging.NewDefaultLoggerFactory()
	f.DefaultLogLevel = logging.LogLevelDisabled
	f.ScopeLevels = nil
	return f
}

// setupMedia 加本端视频轨、接远端视频轨，并在连接建立后起 SCTP 关联。可失败的步骤都在起协程之前。
func (p *Peer) setupMedia() error {
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: mediaClock}, "video", "fraw")
	if err != nil {
		return err
	}
	sender, err := p.pc.AddTrack(track)
	if err != nil {
		return err
	}
	m := &mediaSession{peer: p, conn: newMediaConn(p.ctx, track.WriteRTP), ready: make(chan struct{}), logs: silentLogs()}
	p.media = m
	p.stopTransport = func() error {
		p.mu.Lock()
		assoc := m.assoc
		p.mu.Unlock()
		if assoc != nil {
			_ = assoc.Close()
		}
		err := p.pc.Close()
		_ = m.conn.Close()
		return err
	}
	// RTCP 必须读走，NACK/TWCC 拦截器才会处理对端反馈。
	p.wg.Add(2)
	go func() {
		defer p.wg.Done()
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	go func() { defer p.wg.Done(); m.run() }()
	p.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if remote.Kind() != webrtc.RTPCodecTypeVideo || !m.remote.CompareAndSwap(false, true) {
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		p.wg.Add(1)
		p.mu.Unlock()
		defer p.wg.Done()
		for {
			packet, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			m.conn.deliver(packet.Payload)
		}
	})
	return nil
}

// run 等 ICE/DTLS 建好后按 SDP 角色起 SCTP（发起方 Client、应答方 Server），随后接收对端打开的通道。
func (m *mediaSession) run() {
	p := m.peer
	select {
	case <-p.connected:
	case <-p.ctx.Done():
		return
	}
	timer := time.AfterFunc(mediaSetupTimeout, p.cancel)
	cfg := sctp.Config{NetConn: m.conn, MTU: mediaSCTPMTU, BlockWrite: true, MaxReceiveBufferSize: 1 << 20, MaxMessageSize: 16384, LoggerFactory: m.logs}
	var assoc *sctp.Association
	var err error
	if m.offerer.Load() {
		assoc, err = sctp.ClientContext(p.ctx, cfg)
	} else {
		assoc, err = sctp.ServerWithOptions(cfg)
	}
	timer.Stop()
	if err != nil {
		p.cancel()
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = assoc.Close()
		return
	}
	m.assoc = assoc
	if !m.offerer.Load() {
		m.nextID = 1
	}
	p.mu.Unlock()
	close(m.ready)
	m.acceptLoop(assoc)
	// 关联没了（对端 ABORT、读循环出错）整条会话就不可用：结束 Peer，让出站重建，不留下连得上却开不了通道的僵尸会话。
	p.cancel()
}

func (m *mediaSession) acceptLoop(assoc *sctp.Association) {
	p := m.peer
	for {
		stream, err := assoc.AcceptStream()
		if err != nil {
			return
		}
		handle := p.currentHandler()
		p.mu.Lock()
		ok := handle != nil && !p.closed && len(p.channels)+len(p.pending)+p.opening < 64
		if ok {
			p.opening++
			p.idleCheckLocked()
			p.wg.Add(1)
		}
		p.mu.Unlock()
		if !ok {
			_ = stream.Close()
			continue
		}
		go func() { defer p.wg.Done(); m.accept(stream, handle) }()
	}
}

// accept 读 DCEP 打开消息并按 DataChannel 模式同一规则校验：标签、子协议、可靠有序。
func (m *mediaSession) accept(stream *sctp.Stream, handle func(context.Context, net.Conn)) {
	p := m.peer
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	stream.SetDefaultPayloadType(sctp.PayloadTypeWebRTCBinary)
	dc, err := datachannel.Server(stream, &datachannel.Config{LoggerFactory: m.logs})
	if err != nil || dc.Label != "stream" || dc.Protocol != channelProtocol || dc.ChannelType != datachannel.ChannelTypeReliable || dc.ReliabilityParameter != 0 {
		p.mu.Lock()
		p.opening--
		p.idleCheckLocked()
		p.mu.Unlock()
		if dc != nil {
			_ = dc.Close()
		} else {
			_ = stream.Close()
		}
		return
	}
	_ = stream.SetReadDeadline(time.Time{})
	conn := m.adopt(dc)
	if conn == nil {
		return
	}
	defer conn.Close()
	handle(p.ctx, conn)
}

func (m *mediaSession) open(ctx context.Context) (net.Conn, error) {
	p := m.peer
	select {
	case <-m.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.ctx.Done():
		return nil, net.ErrClosed
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, net.ErrClosed
	}
	if len(p.channels)+len(p.pending)+p.opening >= 64 {
		p.mu.Unlock()
		return nil, ErrFull
	}
	id, assoc := m.nextID, m.assoc
	m.nextID += 2
	p.opening++
	p.idleCheckLocked()
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()
	dc, err := datachannel.Dial(assoc, id, &datachannel.Config{ChannelType: datachannel.ChannelTypeReliable, Label: "stream", Protocol: channelProtocol, LoggerFactory: m.logs})
	if err != nil {
		p.mu.Lock()
		p.opening--
		p.idleCheckLocked()
		p.mu.Unlock()
		return nil, errSignal
	}
	conn := m.adopt(dc)
	if conn == nil {
		return nil, net.ErrClosed
	}
	return conn, nil
}

// adopt 把已打开的通道从预留名额转入活动集合；Peer 已关闭则立即关掉。
func (m *mediaSession) adopt(dc *datachannel.DataChannel) *channelConn {
	p := m.peer
	p.mu.Lock()
	p.opening--
	if p.closed {
		p.mu.Unlock()
		_ = dc.Close()
		return nil
	}
	conn := &channelConn{channel: dc, owner: p, local: frawAddress("local"), remote: frawAddress("peer")}
	p.channels[conn] = struct{}{}
	p.idleCheckLocked()
	p.mu.Unlock()
	return conn
}

// sdpMatchesMode 要求对端 SDP 与本端模式一致：媒体模式恰好一条视频；DataChannel 模式只有 application。
func sdpMatchesMode(text string, media bool) bool {
	parsed, err := (&webrtc.SessionDescription{SDP: text}).Unmarshal()
	if err != nil {
		return false
	}
	video, application, other := 0, 0, 0
	for _, description := range parsed.MediaDescriptions {
		switch description.MediaName.Media {
		case "video":
			video++
		case "application":
			application++
		default:
			other++
		}
	}
	if media {
		return video == 1 && application == 0 && other == 0
	}
	return application >= 1 && video == 0 && other == 0
}
