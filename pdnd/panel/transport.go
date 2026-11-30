package panel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// Transport 是节点到面板的一种通道。三条通道搬的是同一套会话消息，互为备用；
// 面板经 Welcome.transport_policy 决定优先序，节点按它依次尝试（契约见 docs/architecture.md 11.7）。
type Transport string

// 通道名，与面板 settings 里 node.transport_order 的取值同字。
const (
	TransportGRPC      Transport = "grpc"
	TransportWebSocket Transport = "websocket"
	TransportHTTPS     Transport = "https"
)

// DefaultTransportOrder 是面板没说时的优先序。
func DefaultTransportOrder() []Transport {
	return []Transport{TransportGRPC, TransportWebSocket, TransportHTTPS}
}

// 面板 channel 包的路径与头名（panel/internal/module/node/channel/server.go），两边一起改。
const (
	pathWSSession = "/pandora/node/v1/ws/session"
	pathWSEnroll  = "/pandora/node/v1/ws/enroll"
	pathEnroll    = "/pandora/node/v1/enroll"
	pathPollOpen  = "/pandora/node/v1/poll/open"
	pathPollSend  = "/pandora/node/v1/poll/send"
	pathPollRecv  = "/pandora/node/v1/poll/recv"
	pathPollClose = "/pandora/node/v1/poll/close"
	headerSession = "X-Pandora-Session"
	contentFrames = "application/x-pandora-frames"
)

// Channel 是一条备用通道的地址。gRPC 通道就是 SessionOptions.Address，不在这里。
type Channel struct {
	Kind Transport
	// Address 是 host:port（WS 与 HTTPS 缺省端口 9444）。
	Address string
	// ViaCDN 为真表示 WebSocket 的外层 TLS 经 CDN（Cloudflare）终结：外层按系统根验通信域名，
	// 内层仍是面板 CA 的 mTLS。为假时外层也钉面板 CA。只对 WebSocket 有意义。
	ViaCDN bool
}

// DefaultChannelPort 是 WebSocket / HTTPS 通道的缺省端口（面板 grpc.node.channel_addr 缺省 :9444）。
const DefaultChannelPort = "9444"

// ParseChannels 解析安装命令 / 配置里的通道串：`ws=<host:port>,https=<host:port>,wscdn=<host:port>`，
// 项之间逗号分隔；空串表示只有 gRPC。同一种通道只能给一次。
func ParseChannels(s string) ([]Channel, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var out []Channel
	seen := map[Transport]bool{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, addr, ok := strings.Cut(item, "=")
		if !ok {
			return nil, fmt.Errorf("通道 %q 应写成 <类型>=<host:port>", item)
		}
		var ch Channel
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "ws", "websocket":
			ch.Kind = TransportWebSocket
		case "wscdn":
			ch.Kind, ch.ViaCDN = TransportWebSocket, true
		case "https":
			ch.Kind = TransportHTTPS
		default:
			return nil, fmt.Errorf("通道类型 %q 不认识（只有 ws、wscdn、https）", name)
		}
		hostport, err := channelHost(addr)
		if err != nil {
			return nil, fmt.Errorf("通道 %s: %w", name, err)
		}
		if seen[ch.Kind] {
			return nil, fmt.Errorf("通道 %s 给了不止一次", ch.Kind)
		}
		seen[ch.Kind] = true
		ch.Address = hostport
		out = append(out, ch)
	}
	return out, nil
}

// channelHost 补缺省端口 9444，返回 host:port。
func channelHost(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", errors.New("地址为空")
	}
	if strings.Contains(addr, "://") || strings.ContainsAny(addr, "/?#@ ") {
		return "", fmt.Errorf("地址 %q 应为 host 或 host:port", addr)
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		h = strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]")
		if strings.Contains(h, ":") && net.ParseIP(h) == nil {
			return "", fmt.Errorf("地址 %q 不合法: %v", addr, err)
		}
		p = DefaultChannelPort
	}
	if h == "" || p == "" {
		return "", fmt.Errorf("地址 %q 缺主机或端口", addr)
	}
	return net.JoinHostPort(h, p), nil
}

// transportOf 把 proto 枚举换成通道名；不认识的返回空串。
func transportOf(t nodev1.Transport) Transport {
	switch t {
	case nodev1.Transport_TRANSPORT_GRPC:
		return TransportGRPC
	case nodev1.Transport_TRANSPORT_WEBSOCKET:
		return TransportWebSocket
	case nodev1.Transport_TRANSPORT_HTTPS:
		return TransportHTTPS
	default:
		return ""
	}
}

// protoTransport 是 transportOf 的逆，给 Hello.transport 用。
func protoTransport(t Transport) nodev1.Transport {
	switch t {
	case TransportGRPC:
		return nodev1.Transport_TRANSPORT_GRPC
	case TransportWebSocket:
		return nodev1.Transport_TRANSPORT_WEBSOCKET
	case TransportHTTPS:
		return nodev1.Transport_TRANSPORT_HTTPS
	default:
		return nodev1.Transport_TRANSPORT_UNSPECIFIED
	}
}

// orderFromPolicy 把 Welcome 的优先序换成通道名列表：跳过不认识的与重复的，没给或都不认识返回 nil。
func orderFromPolicy(p *nodev1.TransportPolicy) []Transport {
	var out []Transport
	for _, t := range p.GetOrder() {
		name := transportOf(t)
		if name == "" || slices.Contains(out, name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// wireStream 是一条已建立的会话流，三种通道都包成它。Send 只在会话 goroutine 里调；Recv 在收包
// goroutine 里调；Close 结束底层连接。身份失效由实现翻成 errReenrollRequired（gRPC 看 trailer，
// 帧通道看状态码 CodeReenroll），其余结束原因原样返回。
type wireStream interface {
	Send(*nodev1.SessionRequest) error
	Recv() (*nodev1.SessionResponse, error)
	Close() error
}

// transport 是一种通道的客户端：建流、探活。
type transport interface {
	Kind() Transport
	// Address 是给日志看的 host:port。
	Address() string
	// Open 建一条流并带上 x-request-id。帧通道在 Open 里完成 TLS 握手；HTTPS 长轮询到第一次 Send（Hello）才真正 open。
	Open(ctx context.Context, requestID string) (wireStream, error)
	// Probe 只做一次握手并断开，判断通道是否可达（在备用通道上时隔一阵探主用通道）。
	Probe(ctx context.Context) error
}

// probeTimeout 是 Probe 一次的上限。
const probeTimeout = 8 * time.Second
