package frawwire

// Fraw 媒体模式 v1（docs/protocols/fraw.md 5.2）：SDP 只协商一条 VP8 视频收发，代理数据放在 SRTP 加密的
// RTP 载荷里：1 字节 VP8 载荷描述符 + 一个 SCTP 包。SCTP（pion/sctp）跑在这条 RTP 双向通道上负责可靠与拥塞，
// 其上照旧是 pion/datachannel 的 DCEP 通道，标签、协议、64 名额、请求帧与 DataChannel 模式相同。
// 这不是可播放的视频：外部只看得到 RTP 头、RTCP、包长与节奏。

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	// mediaSCTPMTU 让 SCTP 包加 1 字节描述符、RTP 头与 SRTP 认证标签后仍在常见视频包长以内。
	mediaSCTPMTU = 1100
	// mediaQueue 是每条会话的发送队列上限（包）；满了写阻塞，把背压交给 SCTP，不丢包。
	mediaQueue = 1024
	// mediaFrame 是帧节拍（约 30fps），mediaClock 是 VP8 的 90 kHz 时钟。
	mediaFrame = time.Second / 30
	mediaClock = 90000
	// 连续 mediaIdleAfter 没有数据就把填充降到每 mediaIdleFrame 一个（约 1fps，像关了摄像头的通话），
	// 省掉空闲时每秒约 30 个包的收发与唤醒（用户 11-16 定 B3）；一有数据立即发出并恢复 30fps。
	mediaIdleAfter = time.Second
	mediaIdleFrame = time.Second
	// VP8 载荷描述符：S 位标帧首包，N 位（非参考帧）在这里标填充包，接收端丢弃。
	vp8DescStart   = 0x10
	vp8DescPadding = 0x20 | vp8DescStart
	// mediaPayloadType 是本端注册的 VP8 动态载荷类型；实际发出的值由协商结果改写。
	mediaPayloadType = 96
)

// newMediaAPI 只注册 VP8 视频与 Pion 缺省拦截器（RTCP SR/RR、NACK、TWCC），使 RTCP 行为与普通视频通话一致。
func newMediaAPI(se webrtc.SettingEngine) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	feedback := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "transport-cc"}}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: mediaClock, RTCPFeedback: feedback},
		PayloadType:        mediaPayloadType,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	registry := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, registry); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(registry)), nil
}

// mediaConn 把 RTP 视频收发变成 SCTP 用的包式 net.Conn：一次 Read 返回一个 SCTP 包，一次 Write 发一个。
type mediaConn struct {
	write func(*rtp.Packet) error
	in    chan []byte
	out   chan []byte
	ctx   context.Context
	stop  context.CancelFunc
	once  sync.Once
	done  sync.WaitGroup

	deadlineMu   sync.Mutex
	readDeadline time.Time
}

// newMediaConn 的 write 是视频轨的 WriteRTP（测试换成计数器）。
func newMediaConn(parent context.Context, write func(*rtp.Packet) error) *mediaConn {
	ctx, stop := context.WithCancel(parent)
	c := &mediaConn{write: write, in: make(chan []byte, mediaQueue), out: make(chan []byte, mediaQueue), ctx: ctx, stop: stop}
	c.done.Add(1)
	go c.pace()
	return c
}

// pace 按帧节拍发包：有数据立即发出，同一帧（约 33ms）内的包共用时间戳，突发的最后一包置 marker；
// 一整帧没有数据时补一个填充包，保持视频式的连续包流。空闲超过 mediaIdleAfter 改按 mediaIdleFrame 补，
// 时间戳仍按墙钟换算，跳过的帧就像低帧率视频。
func (c *mediaConn) pace() {
	defer c.done.Done()
	start := time.Now()
	var seq uint16
	frameOf := func(now time.Time) uint32 { return uint32(now.Sub(start) / mediaFrame) }
	lastFrame := ^uint32(0)
	// SRTP 未就绪时 Pion 丢弃写入并回 nil；会话关闭由 ctx 结束本循环，写错误不单独处理，SCTP 自己重传。
	send := func(desc byte, body []byte, marker bool) {
		frame := frameOf(time.Now())
		if frame != lastFrame {
			desc |= vp8DescStart
			lastFrame = frame
		} else {
			desc &^= vp8DescStart
		}
		payload := make([]byte, 1+len(body))
		payload[0] = desc
		copy(payload[1:], body)
		seq++
		_ = c.write(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: marker, SequenceNumber: seq,
			Timestamp: frame * (mediaClock / 30)}, Payload: payload})
	}
	ticker := time.NewTicker(mediaFrame)
	defer ticker.Stop()
	sent, idle := false, false
	lastData := time.Now()
	for {
		select {
		case <-c.ctx.Done():
			return
		case packet := <-c.out:
			sent = true
			lastData = time.Now()
			if idle {
				idle = false
				ticker.Reset(mediaFrame)
			}
			send(0, packet, len(c.out) == 0)
		case <-ticker.C:
			if !sent {
				send(vp8DescPadding, nil, true)
			}
			sent = false
			if !idle && time.Since(lastData) >= mediaIdleAfter {
				idle = true
				ticker.Reset(mediaIdleFrame)
			}
		}
	}
}

// deliver 收一个 RTP 载荷：去掉描述符，填充包丢弃；接收队列满时丢包，由 SCTP 重传。
func (c *mediaConn) deliver(payload []byte) {
	if len(payload) < 2 || payload[0]&0x20 != 0 {
		return
	}
	packet := append([]byte(nil), payload[1:]...)
	select {
	case c.in <- packet:
	default:
	}
}

func (c *mediaConn) Read(b []byte) (int, error) {
	c.deadlineMu.Lock()
	deadline := c.readDeadline
	c.deadlineMu.Unlock()
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case packet := <-c.in:
		if len(packet) > len(b) {
			return 0, errors.New("fraw 媒体包超过读缓冲")
		}
		return copy(b, packet), nil
	case <-c.ctx.Done():
		return 0, net.ErrClosed
	case <-timeout:
		return 0, timeoutError{}
	}
}

func (c *mediaConn) Write(b []byte) (int, error) {
	if len(b) > mediaSCTPMTU {
		return 0, errors.New("fraw 媒体包超过 MTU")
	}
	packet := append([]byte(nil), b...)
	select {
	case c.out <- packet:
		return len(b), nil
	case <-c.ctx.Done():
		return 0, net.ErrClosed
	}
}

func (c *mediaConn) Close() error {
	c.once.Do(func() { c.stop(); c.done.Wait() })
	return nil
}

func (c *mediaConn) LocalAddr() net.Addr  { return frawAddress("media-local") }
func (c *mediaConn) RemoteAddr() net.Addr { return frawAddress("media-peer") }
func (c *mediaConn) SetReadDeadline(t time.Time) error {
	c.deadlineMu.Lock()
	c.readDeadline = t
	c.deadlineMu.Unlock()
	return nil
}
func (c *mediaConn) SetWriteDeadline(time.Time) error { return nil }
func (c *mediaConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }

type timeoutError struct{}

func (timeoutError) Error() string   { return "fraw 媒体读超时" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
