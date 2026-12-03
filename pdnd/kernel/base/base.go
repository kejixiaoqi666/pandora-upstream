// Package base 是原生内核的稳定底座：协议适配器与内核之间的契约类型。
//
// 协议只依赖这里的类型与接口，不互相依赖；内核（kernel 包）用类型别名重新导出，
// 调用方的写法不变。这里不放任何协议或传输的实现。
package base

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// InboundSpec is the stable input given to a Pandora-native protocol adapter.
// Adapters must not read panel or database objects directly.
type InboundSpec struct {
	Config     core.InboundConfig
	Generation uint64
}

// DataPlane is the only transport surface an inbound adapter may use for
// routed traffic. It keeps protocol decoding separate from routing and egress.
type DataPlane interface {
	DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error)
	ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error)
}

type AdapterHooks struct {
	DataPlane DataPlane

	// OnConnError 报告单条连接为什么没能服务成功。可以为 nil。
	//
	// 在此之前所有失败——TLS 握手不过、REALITY 校验不通过、用户未授权、
	// 协议解析出错——统统是 conn.Close() 走人。客户端那头只看得到 EOF，
	// 服务端这头什么都不留。排查一个「连不上」的节点时，运维手上没有
	// 任何信息，只能靠猜。
	//
	// 一条连接失败不是服务级故障，所以这里是观测出口而不是错误返回：
	// 实现方自己决定按什么级别记、采样多少、要不要限流。
	OnConnError func(ConnError)

	// Certs 给 cert_mode=acme 的入站按标识符取证书（pdnd/certs.Manager）。可以为 nil：
	// 那时 acme 入站起不来（报 cert_pending），file 入站不受影响。
	Certs core.CertSource

	// FileCerts 登记这个入站用到的手填证书（cert_mode=file），内核经它答「这个入站正在用的证书哪天到期」
	// （NativeCore.InboundCertNotAfter，心跳报的就是它）。可以为 nil（校验、测试）：那时不登记。
	FileCerts *FileCertSet

	// RealityDestDial 换掉 REALITY 拨 dest 的拨号函数。nil（pandora-native 一律如此）时用传输包的缺省：
	// 只连公网、不连本机。只有进程内嵌入 NativeCore 的测试工具会设（见 NativeCore.SetRealityDestDial）。
	RealityDestDial func(ctx context.Context, network, address string) (net.Conn, error)
}

// ConnError 是一条连接的失败现场。
type ConnError struct {
	// Tag 是出问题的入站标签。
	Tag string
	// Protocol 如 vless / vmess。
	Protocol string
	// Stage 失败发生在哪一步，取值见下面的 Stage 常量。
	// 这是最有用的一维：同样是「连不上」，卡在 TLS 握手和卡在用户
	// 鉴权，要查的方向完全不同。
	Stage string
	// Remote 对端地址，可能为 nil。
	Remote net.Addr
	Err    error
}

// 连接失败的阶段。
const (
	// StageTLSHandshake：TLS/REALITY 握手没过。客户端配置、证书、
	// SNI、short-id 对不上都落在这里。
	StageTLSHandshake = "tls-handshake"
	// StageRealityInspect：连上了但拿不到 REALITY 会话信息。
	StageRealityInspect = "reality-inspect"
	// StageSession：握手已过，协议层出错——用户未授权、请求头非法、
	// 流控不支持、目标连不上。
	StageSession = "session"
)

// Adapter is the native protocol boundary. REALITY/XHTTP adapters implement
// this interface directly; they do not embed a complete third-party kernel or
// call panel APIs.
type Adapter interface {
	Protocol() string
	Validate(InboundSpec) error
	Start(context.Context, InboundSpec, AdapterHooks) error
	Close() error
	AddUsers([]core.User) error
	UpsertUsers([]core.User) error
	DelUsers([]string) error
	SnapshotTraffic() ([]core.UserTraffic, error)
	OnlineIPs() map[int64][]string
}

type AdapterFactory func(InboundSpec) (Adapter, error)

// CertExpiry 是一张会热换的证书：NotAfter 返回此刻在服务的那张的到期时间（到了检查间隔会先查一次文件）。
type CertExpiry interface {
	NotAfter() time.Time
}

// FileCertSet 是一个入站登记的手填证书（通常一张）。并发安全。
type FileCertSet struct {
	mu    sync.Mutex
	certs []CertExpiry
}

// Add 登记一张。
func (s *FileCertSet) Add(c CertExpiry) {
	s.mu.Lock()
	s.certs = append(s.certs, c)
	s.mu.Unlock()
}

// NotAfter 返回登记的证书里最早的到期时间；没有登记时返回 false。
func (s *FileCertSet) NotAfter() (time.Time, bool) {
	s.mu.Lock()
	certs := s.certs
	s.mu.Unlock()
	var out time.Time
	for _, c := range certs {
		if t := c.NotAfter(); out.IsZero() || t.Before(out) {
			out = t
		}
	}
	return out, len(certs) > 0
}
