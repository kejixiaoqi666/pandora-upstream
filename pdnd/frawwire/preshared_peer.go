package frawwire

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"github.com/aegispanel/nodeagent/internal/udpbatch"
)

// PresharedOptions只定义本次准备的身份和时效，密码由当前用户事实提供，不使用全局共享口令。
type PresharedOptions struct {
	PeerOptions
	Scope    string
	User     string
	Session  string
	Role     string
	Password string
	Lifetime time.Duration
}

// PresharedPeer保留与所发布候选匹配的真实socket和DTLS证书；描述不能脱离此对象复用。
// 每个对象只允许Start一次，跨对象的会话消费/撤销仍由宿主的逐用户准备表负责。
type PresharedPeer struct {
	peer      *Peer
	gatherer  *webrtc.ICEGatherer
	ice       *webrtc.ICETransport
	dtls      *webrtc.DTLSTransport
	sctp      *webrtc.SCTPTransport
	local     PresharedParameters
	wire      []byte
	password  string
	allow     func(net.IP) bool
	mu        sync.Mutex
	started   bool
	startDone chan struct{}
}

func PreparePreshared(parent context.Context, opts PresharedOptions) (*PresharedPeer, error) {
	// 预共享路径 v1 只走 DataChannel，媒体模式只给 SDP 信令（docs/protocols/fraw.md 5.2）。
	if parent == nil || parent.Err() != nil || opts.Media || opts.Network == nil || opts.AllowIP == nil || opts.AllowRemoteIP == nil || opts.Password == "" || !validPresharedID(opts.Scope) || opts.User == "" || len(opts.User) > 256 || (opts.Role != "controlling" && opts.Role != "controlled") {
		return nil, errSignal
	}
	if opts.Session == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, errSignal
		}
		opts.Session = hex.EncodeToString(id[:])
	}
	if !validPresharedID(opts.Session) || opts.Lifetime < time.Second || opts.Lifetime > 5*time.Minute || opts.Lifetime%time.Second != 0 {
		return nil, errSignal
	}
	ctx, cancel := context.WithCancel(parent)
	p := &Peer{ctx: ctx, cancel: cancel, handler: opts.Handle, channels: make(map[*channelConn]struct{}), pending: make(map[*webrtc.DataChannel]struct{}), connected: make(chan struct{}), idleTimeout: opts.IdleTimeout}
	var settings webrtc.SettingEngine
	settings.SetNet(udpbatch.Net(opts.Network))
	settings.SetIPFilter(opts.AllowIP)
	settings.SetRemoteIPFilter(opts.AllowRemoteIP)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.DetachDataChannels()
	settings.EnableDataChannelBlockWrite(true)
	settings.SetSCTPMaxReceiveBufferSize(1 << 20)
	settings.SetSCTPMaxMessageSize(16384)
	settings.SetICETimeouts(5*time.Second, 10*time.Second, time.Second)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	gatherer, err := api.NewICEGatherer(webrtc.ICEGatherOptions{})
	if err != nil {
		cancel()
		return nil, errSignal
	}
	transport := api.NewICETransport(gatherer)
	dtls, err := api.NewDTLSTransport(transport, nil)
	if err != nil {
		cancel()
		_ = transport.Stop()
		_ = gatherer.Close()
		return nil, errSignal
	}
	sctp := api.NewSCTPTransport(dtls)
	prepared := &PresharedPeer{peer: p, gatherer: gatherer, ice: transport, dtls: dtls, sctp: sctp, password: opts.Password, allow: opts.AllowRemoteIP}
	p.stopTransport = prepared.stop
	p.newChannel = func() (*webrtc.DataChannel, error) {
		select {
		case <-p.connected:
		default:
			return nil, errSignal
		}
		return api.NewDataChannel(sctp, &webrtc.DataChannelParameters{Label: "stream", Protocol: channelProtocol, Ordered: true})
	}
	sctp.OnDataChannel(func(dc *webrtc.DataChannel) { p.acceptChannel(dc, p.currentHandler()) })
	sctp.OnClose(func(error) { go p.Close() })
	dtls.OnStateChange(func(state webrtc.DTLSTransportState) {
		if state == webrtc.DTLSTransportStateFailed || state == webrtc.DTLSTransportStateClosed {
			go p.Close()
		}
	})
	gathered := make(chan struct{})
	gatherer.OnLocalCandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			close(gathered)
		}
	})
	if err := gatherer.Gather(); err != nil {
		_ = p.Close()
		return nil, errSignal
	}
	gatherCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	select {
	case <-gathered:
	case <-gatherCtx.Done():
		_ = p.Close()
		return nil, gatherCtx.Err()
	}
	now := time.Now()
	local := PresharedParameters{Version: 1, Scope: opts.Scope, User: opts.User, Session: opts.Session, Role: opts.Role, IssuedAt: now.Unix(), ExpiresAt: now.Add(opts.Lifetime).Unix()}
	local.ICE, err = gatherer.GetLocalParameters()
	if err == nil {
		local.Candidates, err = gatherer.GetLocalCandidates()
	}
	if err == nil {
		local.DTLS, err = dtls.GetLocalParameters()
	}
	// ORTC在关联建立前GetCapabilities返回0；发布实际配置的接收上限，不拿未建链观测推导能力。
	local.SCTP = webrtc.SCTPCapabilities{MaxMessageSize: 16384}
	local.DTLS.Role = webrtc.DTLSRoleClient
	if opts.Role == "controlled" {
		local.DTLS.Role = webrtc.DTLSRoleServer
	}
	// 序列化快照丢弃上游私有字段，签名与接收方看到的描述完全相同。
	wire, encodeErr := json.Marshal(local)
	if err == nil && encodeErr == nil {
		err = json.Unmarshal(wire, &local)
	}
	if err != nil || encodeErr != nil || local.validate(now, opts.AllowIP) != nil {
		_ = p.Close()
		return nil, errSignal
	}
	local, err = signPreshared(local, opts.Password)
	if err != nil {
		_ = p.Close()
		return nil, errSignal
	}
	prepared.local, prepared.wire = local, nil
	prepared.wire, err = json.Marshal(local)
	if err != nil {
		_ = p.Close()
		return nil, errSignal
	}
	go func() { <-ctx.Done(); _ = p.Close() }()
	go func() {
		timer := time.NewTimer(time.Until(time.Unix(local.ExpiresAt, 0)))
		defer timer.Stop()
		select {
		case <-timer.C:
			_ = p.Close()
		case <-ctx.Done():
		}
	}()
	return prepared, nil
}

func (p *PresharedPeer) Description() []byte { return append([]byte(nil), p.wire...) }
func (p *PresharedPeer) Peer() *Peer         { return p.peer }

// bindHandler仅在预共享握手开始前调用；动态Peer不提供运行中换用户处理器的入口。
func (p *PresharedPeer) bindHandler(handle func(context.Context, net.Conn)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started || p.peer.ctx.Err() != nil {
		return errSignal
	}
	p.peer.handlerMu.Lock()
	defer p.peer.handlerMu.Unlock()
	if p.peer.handler != nil || handle == nil {
		return errSignal
	}
	p.peer.handler = handle
	return nil
}
func (p *PresharedPeer) Close() error { return p.peer.Close() }

// Start在任何拨号之前验证认证描述和配对身份；失败不能自动退回动态信令或其它协议。
func (p *PresharedPeer) Start(request context.Context, remoteWire []byte) error {
	if request == nil {
		return errSignal
	}
	if err := request.Err(); err != nil {
		return err
	}
	remote, err := DecodePreshared(remoteWire, p.password, time.Now(), p.allow)
	if err != nil || remote.Scope != p.local.Scope || remote.User != p.local.User || remote.Session != p.local.Session || remote.Role == p.local.Role {
		return errSignal
	}
	p.mu.Lock()
	if err := request.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	if p.started || p.peer.ctx.Err() != nil || time.Now().Unix() >= p.local.ExpiresAt {
		p.mu.Unlock()
		return errSignal
	}
	p.started, p.startDone = true, make(chan struct{})
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(request, 15*time.Second)
	stopLife := context.AfterFunc(p.peer.ctx, cancel)
	defer func() { stopLife(); cancel() }()
	role := webrtc.ICERoleControlled
	if p.local.Role == "controlling" {
		role = webrtc.ICERoleControlling
	}
	err = p.ice.SetRemoteCandidates(remote.Candidates)
	if err == nil {
		err = p.ice.StartContext(ctx, nil, remote.ICE, &role)
	}
	if err == nil {
		err = p.dtls.StartContext(ctx, remote.DTLS)
	}
	if err == nil {
		err = p.sctp.StartContext(ctx, remote.SCTP)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	close(p.startDone)
	if err != nil {
		_ = p.peer.Close()
		return errSignal
	}
	p.peer.markConnected()
	return nil
}

func (p *PresharedPeer) stop() error {
	// 先关闭ICE打断正在启动的传输，再等待本次启动退出，最后清掉其可能创建的SCTP。
	_ = p.ice.Stop()
	_ = p.dtls.Stop()
	p.mu.Lock()
	done := p.startDone
	p.mu.Unlock()
	if done != nil {
		<-done
	}
	_ = p.sctp.Stop()
	return p.gatherer.Close()
}
