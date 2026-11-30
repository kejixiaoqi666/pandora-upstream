package outbound

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
	"github.com/pion/transport/v5"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("fraw", newFraw) }

// ValidateFrawSettings与构造共用解析器，不创建WebRTC网络或发送信令。
func ValidateFrawSettings(settings map[string]any) error {
	_, _, _, err := parseFrawConfig(settings)
	return err
}

// FrawNetworkProvider 由平台宿主显式提供 ICE 所需完整网络，不在协议内回退到裸 socket。
type FrawNetworkProvider interface {
	FrawNetwork() (transport.Net, error)
}

type FrawConfig struct {
	Endpoint          string   `json:"endpoint"`
	Signaling         string   `json:"signaling,omitempty"`
	User              string   `json:"user"`
	Password          string   `json:"password"`
	ServerName        string   `json:"server_name,omitempty"`
	CertificateSHA256 string   `json:"certificate_sha256,omitempty"`
	CandidateIPs      []string `json:"candidate_ips"`
	LocalCandidateIPs []string `json:"local_candidate_ips,omitempty"`
	Mode              string   `json:"mode"`
	WireVersion       int      `json:"wire_version"`
}

type frawOut struct {
	instanceIdentity
	tag        string
	cfg        FrawConfig
	http       *http.Client
	transport  *http.Transport
	network    transport.Net
	allowed    map[netip.Addr]bool
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	closed     bool
	maxPeers   int              // 0 取 frawMaxPeers，测试里压小用
	peers      []*frawwire.Peer // 活着的会话；每条最多 64 个通道，满了再建下一条
	connecting chan struct{}
	retryAt    time.Time
	lastErr    error
	idle       time.Duration
	warmIdle   time.Duration
	logf       func(format string, args ...any)
}

var errFrawConnect = errors.New("fraw 上游连接或认证失败")

// frawPeerIdle：Peer 上没有任何通道满这么久就关掉，下次请求再建（用户 11-16 定「空闲回收」）。
// 订阅里没被选中的 Fraw 节点被测速连过一次后不再常驻发包，手机无线电才能睡下去。
const frawPeerIdle = time.Minute

// 建会话（信令→ICE→DTLS→SCTP）的重试与时限：冷启动实测约 3.4 s，单次失败多半是丢包或
// 信令偶发，同一次等待里重试，等待中的连接不会被一次失败全部拒绝。
const (
	frawConnectAttempts = 3
	frawConnectBackoff  = 300 * time.Millisecond
	frawAttemptTimeout  = 8 * time.Second
	frawConnectTimeout  = 20 * time.Second
	// 会话通道数满（64）时，突发连接排队等名额的轮询间隔。
	frawFullPoll = 30 * time.Millisecond
	// 同时存在的会话上限：一条会话 64 个通道，Chrome 8K、Telegram 等一起开连接时一条不够用。
	// 节点侧每用户另有会话数限制，客户端不超过这个数。
	frawMaxPeers = 4
)

// frawWarmIdle：由 Warm 预热出来的会话（节点被选中，随时会有流量）空闲多久才回收。
// 比普通会话长，避免选中后停一会儿再用又要重等 3 秒多；没被选中的节点不会走到这里。
const frawWarmIdle = 5 * time.Minute

func parseFrawConfig(settings map[string]any) (FrawConfig, *url.URL, map[netip.Addr]bool, error) {
	var cfg FrawConfig
	b, err := json.Marshal(settings)
	if err != nil || jsoncheck.ObjectNoNull(b) != nil {
		return cfg, nil, nil, errors.New("fraw 配置不合法")
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil {
		return cfg, nil, nil, errors.New("fraw 配置字段或类型不合法")
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" || u.Opaque != "" {
		return cfg, nil, nil, errors.New("fraw endpoint 需要无路径和凭据的 HTTPS 来源")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return cfg, nil, nil, errors.New("fraw endpoint 端口不合法")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return cfg, nil, nil, errors.New("fraw endpoint 端口不能为空")
	}
	if cfg.WireVersion != 1 || (cfg.Mode != "datachannel" && cfg.Mode != "media") || cfg.User == "" || len(cfg.User) > 256 || cfg.Password == "" {
		return cfg, nil, nil, errors.New("fraw 需要 wire_version=1、datachannel 或 media 与有效身份凭据")
	}
	if cfg.Signaling == "" {
		cfg.Signaling = "https"
	}
	if cfg.Signaling != "https" && cfg.Signaling != "websocket" && cfg.Signaling != "preshared" {
		return cfg, nil, nil, errors.New("fraw 信令模式不支持")
	}
	// 媒体模式只走 SDP 信令；预共享 v1 只有 DataChannel（docs/protocols/fraw.md 5.2）。
	if cfg.Mode == "media" && cfg.Signaling == "preshared" {
		return cfg, nil, nil, errors.New("fraw 媒体模式不支持预共享信令")
	}
	if cfg.CertificateSHA256 != "" {
		pin, err := hex.DecodeString(cfg.CertificateSHA256)
		if err != nil || len(pin) != sha256.Size {
			return cfg, nil, nil, errors.New("fraw 证书钉扎需要64位SHA256十六进制")
		}
	}
	if len(cfg.CandidateIPs) == 0 || len(cfg.CandidateIPs) > 16 {
		return cfg, nil, nil, errors.New("fraw 需要1–16个显式远端候选IP")
	}
	allowed := make(map[netip.Addr]bool)
	for _, value := range cfg.CandidateIPs {
		ip, err := netip.ParseAddr(value)
		if err != nil || ip.Zone() != "" {
			return cfg, nil, nil, errors.New("fraw 候选地址不合法")
		}
		ip = ip.Unmap()
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || allowed[ip] {
			return cfg, nil, nil, errors.New("fraw 候选地址不合法或重复")
		}
		allowed[ip] = true
	}
	if cfg.LocalCandidateIPs != nil {
		if len(cfg.LocalCandidateIPs) == 0 || len(cfg.LocalCandidateIPs) > 16 {
			return cfg, nil, nil, errors.New("fraw 本地候选筛选需要1–16个IP")
		}
		seen := make(map[netip.Addr]bool)
		for _, value := range cfg.LocalCandidateIPs {
			ip, err := netip.ParseAddr(value)
			if err != nil || ip.Zone() != "" {
				return cfg, nil, nil, errors.New("fraw 本地候选地址不合法")
			}
			ip = ip.Unmap()
			if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || seen[ip] {
				return cfg, nil, nil, errors.New("fraw 本地候选地址不合法或重复")
			}
			seen[ip] = true
		}
	}
	return cfg, u, allowed, nil
}

func newFraw(o Options) (Outbound, error) {
	cfg, u, allowed, err := parseFrawConfig(o.Settings)
	if err != nil {
		return nil, err
	}
	provider, ok := o.Dialer.(FrawNetworkProvider)
	if !ok {
		return nil, errors.New("fraw 缺少平台WebRTC网络能力")
	}
	network, err := provider.FrawNetwork()
	if err != nil || network == nil {
		return nil, errors.New("fraw 平台WebRTC网络不可用")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: cfg.ServerName}
	if tlsConfig.ServerName == "" {
		tlsConfig.ServerName = u.Hostname()
	}
	if cfg.CertificateSHA256 != "" {
		pin, _ := hex.DecodeString(cfg.CertificateSHA256)
		tlsConfig.InsecureSkipVerify = true
		tlsConfig.VerifyPeerCertificate = func(certs [][]byte, _ [][]*x509.Certificate) error {
			if len(certs) == 0 {
				return errFrawConnect
			}
			hash := sha256.Sum256(certs[0])
			if subtle.ConstantTimeCompare(hash[:], pin) != 1 {
				return errFrawConnect
			}
			return nil
		}
	}
	t := &http.Transport{TLSClientConfig: tlsConfig, Proxy: nil, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 15 * time.Second, MaxResponseHeaderBytes: 16 << 10, MaxConnsPerHost: 2, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return o.Dialer.DialContext(ctx, network, M.ParseSocksaddr(address))
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &frawOut{tag: o.Tag, cfg: cfg, http: &http.Client{Transport: t, Timeout: 15 * time.Second}, transport: t, network: network, allowed: allowed, ctx: ctx, cancel: cancel, idle: frawPeerIdle, warmIdle: frawWarmIdle, logf: o.Logf}, nil
}

func (f *frawOut) Tag() string  { return f.tag }
func (f *frawOut) Type() string { return "fraw" }

func (f *frawOut) session(ctx context.Context) (*frawwire.Peer, error) {
	return f.sessionExcept(ctx, nil)
}

func (f *frawOut) peerLimit() int {
	if f.maxPeers > 0 {
		return f.maxPeers
	}
	return frawMaxPeers
}

// pruneLocked 关掉并去掉已断开的会话。
func (f *frawOut) pruneLocked() {
	live := f.peers[:0]
	for _, p := range f.peers {
		select {
		case <-p.Done():
			_ = p.Close()
		default:
			live = append(live, p)
		}
	}
	clear(f.peers[len(live):])
	f.peers = live
}

// firstPeer 返回最早建立且还活着的会话（没有则 nil）。
func (f *frawOut) firstPeer() *frawwire.Peer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneLocked()
	if len(f.peers) == 0 {
		return nil
	}
	return f.peers[0]
}

// sessionExcept 返回一条不在 skip 里的会话（skip 是刚报过通道已满的）。能用的都在 skip 里时再建一条；
// 已到 frawMaxPeers 上限或新会话刚失败退避中，返回 frawwire.ErrFull，由调用方排队等名额。
func (f *frawOut) sessionExcept(ctx context.Context, skip map[*frawwire.Peer]bool) (*frawwire.Peer, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			return nil, net.ErrClosed
		}
		f.pruneLocked()
		for _, p := range f.peers {
			if !skip[p] {
				f.mu.Unlock()
				return p, nil
			}
		}
		if f.connecting != nil {
			wait := f.connecting
			f.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if len(f.peers) >= f.peerLimit() {
			f.mu.Unlock()
			return nil, frawwire.ErrFull
		}
		if time.Now().Before(f.retryAt) {
			err := f.lastErr
			if len(f.peers) > 0 {
				err = frawwire.ErrFull
			}
			f.mu.Unlock()
			return nil, err
		}
		wait := make(chan struct{})
		f.connecting = wait
		f.mu.Unlock()
		go f.connect(wait, f.idle)
	}
}

func (f *frawOut) allowLocalCandidate(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
		return false
	}
	if f.cfg.LocalCandidateIPs == nil {
		return true
	}
	for _, value := range f.cfg.LocalCandidateIPs {
		if netip.MustParseAddr(value).Unmap() == addr.Unmap() {
			return true
		}
	}
	return false
}

// Warm 在后台建好会话；已有可用会话、正在建立或刚失败（退避中）时什么也不做。
func (f *frawOut) Warm() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.pruneLocked()
	if len(f.peers) > 0 || f.connecting != nil || time.Now().Before(f.retryAt) {
		f.mu.Unlock()
		return
	}
	wait := make(chan struct{})
	f.connecting = wait
	f.mu.Unlock()
	go f.connect(wait, f.warmIdle)
}

func (f *frawOut) log(format string, args ...any) {
	if f.logf != nil {
		f.logf(format, args...)
	}
}

// dialPeer 完成一次完整的建会话：信令、ICE、DTLS、SCTP。失败时已关闭半成品。
func (f *frawOut) dialPeer(ctx context.Context, idle time.Duration) (*frawwire.Peer, error) {
	opts := frawwire.PeerOptions{Network: f.network,
		AllowIP:       f.allowLocalCandidate,
		AllowRemoteIP: func(ip net.IP) bool { addr, ok := netip.AddrFromSlice(ip); return ok && f.allowed[addr.Unmap()] },
		Media:         f.cfg.Mode == "media",
		IdleTimeout:   idle,
	}
	var peer *frawwire.Peer
	var err error
	if f.cfg.Signaling == "preshared" {
		var session [16]byte
		if _, err = rand.Read(session[:]); err == nil {
			peer, err = frawwire.ConnectPreshared(f.ctx, ctx, f.http, f.cfg.Endpoint, f.cfg.User, f.cfg.Password, hex.EncodeToString(session[:]), opts)
		}
	} else {
		peer, err = frawwire.NewPeer(f.ctx, opts)
	}
	if err == nil && f.cfg.Signaling != "preshared" {
		var offer, answer string
		offer, err = peer.Offer(ctx)
		if err == nil {
			if f.cfg.Signaling == "websocket" {
				answer, err = frawwire.ExchangeSignalWebSocket(ctx, f.http, f.cfg.Endpoint, f.cfg.User, f.cfg.Password, offer)
			} else {
				answer, err = frawwire.ExchangeSignal(ctx, f.http, f.cfg.Endpoint, f.cfg.User, f.cfg.Password, offer)
			}
		}
		if err == nil {
			err = peer.ApplyAnswer(answer)
		}
		if err == nil {
			err = peer.WaitConnected(ctx)
		}
	}
	if err != nil && peer != nil {
		_ = peer.Close()
		peer = nil
	}
	return peer, err
}

// connect 在后台建会话，最多 frawConnectAttempts 次。期间 session() 里等待的连接一直排队，
// 只有全部尝试都失败才一起拿到 errFrawConnect。失败原因写宿主日志（去掉端点地址）。
func (f *frawOut) connect(wait chan struct{}, idle time.Duration) {
	ctx, cancel := context.WithTimeout(f.ctx, frawConnectTimeout)
	defer cancel()
	begun := time.Now()
	var peer *frawwire.Peer
	var err error
	for attempt := 1; attempt <= frawConnectAttempts; attempt++ {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, frawAttemptTimeout)
		started := time.Now()
		peer, err = f.dialPeer(attemptCtx, idle)
		attemptCancel()
		if err == nil {
			break
		}
		f.log("fraw 建立会话失败（第 %d/%d 次，用时 %d ms）：%s", attempt, frawConnectAttempts, time.Since(started).Milliseconds(), f.redact(err))
		if attempt == frawConnectAttempts || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(frawConnectBackoff):
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	if f.closed {
		if peer != nil {
			_ = peer.Close()
		}
	} else if err != nil {
		f.lastErr = errFrawConnect
		f.retryAt = time.Now().Add(time.Second)
	} else {
		f.log("fraw 会话已建立（共用 %d ms）", time.Since(begun).Milliseconds())
		f.peers = append(f.peers, peer)
		f.lastErr = nil
		f.retryAt = time.Time{}
	}
	f.connecting = nil
	close(wait)
	f.mu.Unlock()
}

// redact 去掉错误文本里的端点地址，其余原样保留（Pion 与 HTTP 的错误不含密钥）。
func (f *frawOut) redact(err error) string {
	text := err.Error()
	if f.cfg.Endpoint != "" {
		text = strings.ReplaceAll(text, f.cfg.Endpoint, "<endpoint>")
	}
	return text
}

// withSession 在有空位的会话上发起请求；拿到会话后它正好空闲到点被回收（或刚断开）时换新会话重试一次。
// 一条会话通道满了就换下一条、没有就再建一条；会话数到上限仍满时排队等名额，直到调用方 ctx 到期。
func withSession[T any](ctx context.Context, f *frawOut, do func(*frawwire.Peer) (T, error)) (T, *frawwire.Peer, error) {
	var zero T
	full := map[*frawwire.Peer]bool{}
	for attempt := 0; ; attempt++ {
		peer, err := f.sessionExcept(ctx, full)
		if errors.Is(err, frawwire.ErrFull) {
			select {
			case <-time.After(frawFullPoll):
			case <-ctx.Done():
				return zero, nil, ctx.Err()
			}
			clear(full) // 名额随时会空出来，下一轮重新看所有会话
			attempt--
			continue
		}
		if err != nil {
			return zero, nil, err
		}
		value, err := do(peer)
		if err == nil {
			return value, peer, nil
		}
		if ctx.Err() != nil {
			return zero, nil, ctx.Err()
		}
		if errors.Is(err, frawwire.ErrFull) {
			full[peer] = true
			attempt-- // 换会话不占「换新会话重试一次」的机会
			continue
		}
		select {
		case <-peer.Done():
			if attempt == 0 {
				continue
			}
		default:
		}
		return zero, nil, errFrawConnect
	}
}

func (f *frawOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	conn, _, err := withSession(ctx, f, func(p *frawwire.Peer) (net.Conn, error) { return p.DialTCP(ctx, dest) })
	return conn, err
}
func (f *frawOut) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	conn, peer, err := withSession(ctx, f, func(p *frawwire.Peer) (net.PacketConn, error) { return p.ListenUDP(ctx, dest) })
	if err != nil {
		return nil, err
	}
	packet := &frawPacketConn{PacketConn: conn, peer: peer, closed: make(chan struct{})}
	go packet.monitor()
	return packet, nil
}

type frawPacketConn struct {
	net.PacketConn
	peer   *frawwire.Peer
	closed chan struct{}
	once   sync.Once
}

func (c *frawPacketConn) Close() error {
	var err error
	c.once.Do(func() {
		close(c.closed)
		err = c.PacketConn.Close()
	})
	return err
}

func (c *frawPacketConn) monitor() {
	select {
	case <-c.peer.Done():
		_ = c.Close()
	case <-c.closed:
	}
}
func (f *frawOut) Close() error {
	f.mu.Lock()
	f.closed = true
	f.cancel()
	peers, wait := f.peers, f.connecting
	f.peers = nil
	f.mu.Unlock()
	for _, peer := range peers {
		_ = peer.Close()
	}
	if wait != nil {
		<-wait
	}
	f.transport.CloseIdleConnections()
	return nil
}
