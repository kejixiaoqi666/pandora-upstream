package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"

	"github.com/aegispanel/nodeagent/kernel/base"
)

// 契约类型定义在 base 包，这里重新导出，调用方写法不变。
type (
	InboundSpec    = base.InboundSpec
	DataPlane      = base.DataPlane
	AdapterHooks   = base.AdapterHooks
	ConnError      = base.ConnError
	Adapter        = base.Adapter
	AdapterFactory = base.AdapterFactory
)

const (
	StageTLSHandshake   = base.StageTLSHandshake
	StageRealityInspect = base.StageRealityInspect
	StageSession        = base.StageSession
)

type AdapterRegistry struct {
	mu        sync.RWMutex
	factories map[string]AdapterFactory
}

func NewAdapterRegistry() *AdapterRegistry {
	return &AdapterRegistry{factories: make(map[string]AdapterFactory)}
}

func (r *AdapterRegistry) Register(protocol string, factory AdapterFactory) error {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol == "" || factory == nil {
		return fmt.Errorf("协议和适配器工厂不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.factories[protocol]; exists {
		return fmt.Errorf("协议 %q 已注册", protocol)
	}
	r.factories[protocol] = factory
	return nil
}

func (r *AdapterRegistry) New(spec InboundSpec) (Adapter, error) {
	protocol := strings.ToLower(strings.TrimSpace(spec.Config.Protocol))
	r.mu.RLock()
	factory, ok := r.factories[protocol]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("原生内核不支持协议 %q", protocol)
	}
	adapter, err := factory(spec)
	if err != nil {
		return nil, fmt.Errorf("创建 %s 原生适配器: %w", protocol, err)
	}
	if adapter == nil || strings.ToLower(strings.TrimSpace(adapter.Protocol())) != protocol {
		return nil, fmt.Errorf("协议 %q 适配器返回了不一致的协议标识", protocol)
	}
	if err := adapter.Validate(spec); err != nil {
		return nil, fmt.Errorf("校验 %s 原生适配器: %w", protocol, err)
	}
	return adapter, nil
}

func (r *AdapterRegistry) Types() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	types := make([]string, 0, len(r.factories))
	for protocol := range r.factories {
		types = append(types, protocol)
	}
	sort.Strings(types)
	return types
}

// reportAdapterConnError 把一条连接的失败原因交给 hook。
//
// 抽成包级函数是因为每个协议都需要它，而各协议自己实现的话，「哪些错误
// 不该上报」这条规则就会各写一遍、各漏一处。Trojan 一度把 handleConn 的
// 返回值直接 `_ =` 掉，结果互操作失败时服务端一行日志都没有，只能靠猜。
//
// io.EOF 和 net.ErrClosed 每条连接正常结束时都会出现，报上去只会把真正
// 的错误淹掉。context.Canceled 只在入站被关闭、热替换时出现，那是我们
// 自己收摊，不是连接失败。
func reportAdapterConnError(hook func(ConnError), tag, protocol, stage string, conn net.Conn, err error) {
	var remote net.Addr
	if conn != nil {
		remote = conn.RemoteAddr()
	}
	reportAdapterConnErrorAddr(hook, tag, protocol, stage, remote, err)
}

// reportAdapterConnErrorAddr 是给拿不到 net.Conn 的失败点用的：QUIC 连接、
// HTTP 层的伪装回落、上游库的日志桥，手上只有对端地址甚至连地址都没有。
func reportAdapterConnErrorAddr(hook func(ConnError), tag, protocol, stage string, remote net.Addr, err error) {
	if err == nil {
		return
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		return
	}
	ev := ConnError{Tag: tag, Protocol: protocol, Stage: stage, Remote: remote, Err: err}
	// 防御层的信号与观测钩子是两件事：没挂钩子（测试里直接构造的适配器）也照样计信号。
	emitSignal(ev)
	if hook == nil {
		return
	}
	hook(ev)
}
