package reality

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/handoff"
	ireality "github.com/aegispanel/nodeagent/internal/reality"
)

// DialContext is intentionally explicit. REALITY needs a fallback
// destination to produce a browser-compatible server flight; the native
// listener owns the authenticated handoff after the handshake completes.
type DialContext func(context.Context, string, string) (net.Conn, error)

// Listener owns the socket, handshake worker and authenticated
// connection queue. Clients rejected before authentication are relayed to
// the configured dest (upstream REALITY fallback) by the handoff worker and
// never reach a protocol adapter.
type Listener struct {
	host    Host
	inner   net.Listener
	config  *ireality.Config
	conns   chan net.Conn
	done    chan struct{}
	workers sync.WaitGroup
	once    sync.Once
	mu      sync.RWMutex
	err     error
	// handshaking 是握手 worker 手里还没交出去的原始连接。Close 要关掉它们：
	// 不关的话 Close 之后 acceptHandoff 还得等每条连接的 15 秒截止时间自己
	// 到点，适配器 Close 跟着卡住。
	handshaking map[net.Conn]struct{}

	onHandshakeError func(net.Addr, error)
}

// SetHandshakeErrorHandler 注册握手失败的观测出口。
//
// REALITY 握手失败在这里是常态而不是异常——任何扫描器、任何拿错
// public-key 的客户端都会走到。所以它不该中断服务，但也不该像原来那样
// 一声不响地丢掉：那样一个「客户端连不上」的报障，服务端手里一条线索
// 都没有，只能猜是 short-id 错了、SNI 错了还是公钥错了。
//
// 必须在 Serve/Accept 之前调用。
func (l *Listener) SetHandshakeErrorHandler(fn func(net.Addr, error)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.onHandshakeError = fn
	l.mu.Unlock()
}

func (l *Listener) reportHandshakeError(remote net.Addr, err error) {
	l.mu.RLock()
	fn := l.onHandshakeError
	l.mu.RUnlock()
	if fn != nil {
		fn(remote, err)
	}
}

type Session struct {
	Conn          net.Conn
	RemoteAddr    net.Addr
	ClientVersion [3]byte
	ClientTime    time.Time
	ShortID       [8]byte
}

type sessionContextKey struct{}

func WithSession(ctx context.Context, session Session) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, session)
}

func SessionFromContext(ctx context.Context) (Session, bool) {
	if ctx == nil {
		return Session{}, false
	}
	session, ok := ctx.Value(sessionContextKey{}).(Session)
	return session, ok && session.Conn != nil
}

func Inspect(conn net.Conn) (Session, bool) {
	realityConn, ok := conn.(*ireality.Conn)
	if !ok || realityConn == nil {
		return Session{}, false
	}
	return Session{
		Conn:          conn,
		RemoteAddr:    conn.RemoteAddr(),
		ClientVersion: realityConn.ClientVer,
		ClientTime:    realityConn.ClientTime,
		ShortID:       realityConn.ClientShortId,
	}, true
}

func (l *Listener) Serve(ctx context.Context, handler func(context.Context, Session) error) error {
	if ctx == nil {
		return fmt.Errorf("reality serve context 不能为空")
	}
	if handler == nil {
		return fmt.Errorf("reality serve handler 不能为空")
	}
	closed := make(chan struct{})
	defer close(closed)
	go func() {
		select {
		case <-ctx.Done():
			_ = l.Close()
		case <-closed:
		}
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		session, ok := Inspect(conn)
		if !ok {
			_ = conn.Close()
			continue
		}
		go func() {
			defer conn.Close()
			_ = handler(WithSession(ctx, session), session)
		}()
	}
}

func Listen(network, address string, spec ServerConfig, dial DialContext, host Host) (*Listener, error) {
	if host == nil {
		return nil, fmt.Errorf("reality 需要宿主 Host")
	}
	if network == "" {
		return nil, fmt.Errorf("reality network 不能为空")
	}
	if address == "" {
		return nil, fmt.Errorf("reality listen address 不能为空")
	}
	if err := ValidateServerConfig(spec); err != nil {
		return nil, err
	}
	inner, err := handoff.Listen(network, address)
	if err != nil {
		return nil, fmt.Errorf("reality 监听 %s/%s: %w", network, address, err)
	}
	listener, err := ListenOn(inner, network, spec, dial, host)
	if err != nil {
		_ = inner.Close()
		return nil, err
	}
	return listener, nil
}

// ListenOn 在已有的底层监听器上起 REALITY 监听器（Listen 的后半；底层监听器的所有权交给返回值）。
func ListenOn(inner net.Listener, network string, spec ServerConfig, dial DialContext, host Host) (*Listener, error) {
	if host == nil {
		return nil, fmt.Errorf("reality 需要宿主 Host")
	}
	if err := ValidateServerConfig(spec); err != nil {
		return nil, err
	}
	if dial == nil {
		// 缺省 dest 拨号器只连公网、不连本机（core.DialPublic）：认证不过的连接都被原样双向转发到 dest，
		// dest 来自面板配置，指到回环、内网或节点自己就等于给所有人开了一条通往本机与内网的 TCP 转发
		// （面板本来就要求 dest 填公网域名）。要连别处（测试里的 dest 在回环上）由调用方传 dial。
		// dest 拨不通时别让握手 worker 挂在系统级 TCP 超时上。
		dialer := net.Dialer{Timeout: host.HandshakeTimeout()}
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return core.DialPublic(ctx, dialer, network, address)
		}
	}
	config := &ireality.Config{
		DialContext: dial,
		Type:        network,
		Dest:        spec.Dest,
		ServerNames: CloneNames(spec.ServerNames),
		PrivateKey:  append([]byte(nil), spec.PrivateKey...),
		ShortIds:    CloneShortIDs(spec.ShortIDs),
		ShortIdMark: true,
		MaxTimeDiff: spec.MaxTimeDiff,
		Xver:        spec.Xver,
	}
	// REALITY 只发它自己那个一字节的合成票据（长度伪装用），绝不能发
	// 标准的真票据：记录层里把票据改扮成 application_data 的那段改写
	// 假定 payload 只有一字节，真票据经它一改就成了非法握手消息，对端
	// 直接回 unexpected_message。
	config.SessionTicketsDisabled = true
	config.OnClientHello = host.ObserveClientHello
	listener := &Listener{host: host, inner: inner, config: config, conns: make(chan net.Conn), done: make(chan struct{})}
	go listener.acceptHandoff()
	return listener, nil
}

// acceptHandoff 是 REALITY 监听器自己的 Accept 循环。以前任何一次 Accept
// 出错（包括 EMFILE 这种过一会儿就好的）都会关掉 conns，整个入站永久停止
// 接客直到重启；现在走 runAcceptLoop 的退避，只有 Close 或底层监听器已关
// 才退出。
func (l *Listener) acceptHandoff() {
	var lastErr error
	l.host.RunAcceptLoop(l.done, func() (net.Conn, error) {
		raw, err := l.inner.Accept()
		lastErr = err
		return raw, err
	}, l.startHandshake)
	l.workers.Wait()
	l.mu.Lock()
	if lastErr != nil {
		l.err = lastErr
	}
	l.mu.Unlock()
	close(l.conns)
}

// startHandshake 登记原始连接并起握手 worker，立刻返回。
func (l *Listener) startHandshake(raw net.Conn) {
	// 握手并发按来源限：超限的连接直接关，不登记、不起 worker。
	hsRelease, ok := l.host.AcquireHandshake(raw.RemoteAddr())
	if !ok {
		_ = raw.Close()
		return
	}
	l.mu.Lock()
	select {
	case <-l.done:
		l.mu.Unlock()
		hsRelease()
		_ = raw.Close()
		return
	default:
	}
	if l.handshaking == nil {
		l.handshaking = make(map[net.Conn]struct{})
	}
	l.handshaking[raw] = struct{}{}
	l.workers.Add(1)
	l.mu.Unlock()
	go func(raw net.Conn) {
		defer l.workers.Done()
		defer hsRelease()
		// L3 来源在握手前被固定延迟；延迟期间连接已登记在 handshaking 里，Close 照样关得到。
		if d, tpRelease := l.host.Tarpit(raw.RemoteAddr()); d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-l.done:
				timer.Stop()
			}
			tpRelease()
		}
		defer func() {
			l.mu.Lock()
			delete(l.handshaking, raw)
			l.mu.Unlock()
		}()
		// Scanner connections must not pin a handshake worker forever. The
		// deadline is cleared only after the authenticated handoff succeeds.
		_ = raw.SetDeadline(time.Now().Add(15 * time.Second))
		remote := raw.RemoteAddr()
		conn, err := ireality.ServerHandoff(context.Background(), raw, l.config)
		if err != nil {
			// 原来这里是光秃秃一个 return：错误丢掉，raw 也不关。
			// 前者让「客户端连不上」变成无从查起，后者在被扫描时
			// 每条连接都要占满 15 秒 deadline 才释放。
			// Close 关掉握手中的连接不算握手失败，不上报。
			closing := false
			select {
			case <-l.done:
				closing = true
			default:
				l.reportHandshakeError(remote, err)
			}
			// 转发 dest 可能长达数分钟，握手名额此刻就还。
			hsRelease()
			// 认证判定之前被拒（探测、错 SNI、明文 HTTP、错公钥）：与上游
			// XTLS/REALITY 一样把连接整个转给 dest，探测方看到的就是 dest
			// 本身。raw 仍登记在 handshaking 里，Close 照样关得到。
			var rejected *ireality.RejectedError
			if errors.As(err, &rejected) && rejected.Target != nil {
				if !closing {
					l.host.Fallback(remote, raw, rejected.Target)
				}
				_ = rejected.Target.Close()
			}
			_ = raw.Close()
			return
		}
		_ = conn.SetDeadline(time.Time{})
		l.observeShortID(conn)
		select {
		case l.conns <- conn:
		case <-l.done:
			_ = conn.Close()
		}
	}(raw)
}

func ValidateServerConfig(spec ServerConfig) error {
	if spec.Dest == "" || len(spec.PrivateKey) != 32 || len(spec.ServerNames) == 0 || len(spec.ShortIDs) == 0 {
		return fmt.Errorf("reality 服务端配置不完整")
	}
	if spec.MaxTimeDiff < 0 {
		return fmt.Errorf("reality max_time_diff 不能为负数")
	}
	return nil
}

func CloneNames(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for name, enabled := range src {
		dst[name] = enabled
	}
	return dst
}

func CloneShortIDs(src map[[8]byte]bool) map[[8]byte]bool {
	dst := make(map[[8]byte]bool, len(src))
	for id, enabled := range src {
		dst[id] = enabled
	}
	return dst
}

func (l *Listener) Accept() (net.Conn, error) {
	if l == nil || l.inner == nil || l.conns == nil {
		return nil, fmt.Errorf("reality listener 未初始化")
	}
	conn, ok := <-l.conns
	if !ok {
		l.mu.RLock()
		err := l.err
		l.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		return nil, net.ErrClosed
	}
	return conn, nil
}

func (l *Listener) Addr() net.Addr {
	if l == nil || l.inner == nil {
		return nil
	}
	return l.inner.Addr()
}

func (l *Listener) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		// done 与 handshaking 的快照在同一把锁里：startHandshake 要么在这之前
		// 登记（被这里关掉），要么在这之后看到 done 已关（自己关掉）。
		l.mu.Lock()
		close(l.done)
		handshaking := make([]net.Conn, 0, len(l.handshaking))
		for raw := range l.handshaking {
			handshaking = append(handshaking, raw)
		}
		l.mu.Unlock()
		if l.inner != nil {
			err := l.inner.Close()
			l.mu.Lock()
			l.err = err
			l.mu.Unlock()
		}
		for _, raw := range handshaking {
			_ = raw.Close()
		}
	})
	return nil
}

// observeShortID 把专属 short_id（ShortIds 里没有原值、后 4 字节带码）交给宿主记录；普通 short_id 不报。
func (l *Listener) observeShortID(conn net.Conn) {
	rc, ok := conn.(*ireality.Conn)
	if !ok || rc == nil || !ireality.ShortIdMarked(rc.ClientShortId) || l.config.ShortIds[rc.ClientShortId] {
		return
	}
	l.host.ObserveShortID(conn.LocalAddr(), conn.RemoteAddr(), rc.ConnectionState().ServerName, rc.ClientShortId)
}
