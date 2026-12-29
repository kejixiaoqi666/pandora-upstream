package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/certs"
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/panel"
)

func (t *tenant) drainDir() string {
	return filepath.Join(t.spec.StateDir, "drain", fmt.Sprintf("%x", sha256.Sum256([]byte(t.identity.ServerID()))))
}

// tenant 是进程里接入的一个面板：自己的身份、会话、node.Server 与证书管理，和别的面板共用同一个内核。
// 面板只有一个时（绝大多数部署）view 为空，Server 直接用内核，行为与多面板支持加入之前完全一致。
type tenant struct {
	spec     panelSpec
	identity *panel.Identity
	log      *slog.Logger
	// view 是共享内核上这个面板的视图（多面板时才有），见 core.ScopedCore。
	view  *core.ScopedCore
	certs *certs.Manager
	srv   *node.Server

	loopDone chan struct{}
	sessDone chan struct{}
}

// kernelFor 是交给 node.Server 的内核：单面板用内核本身，多面板用加了 tag 前缀的视图。
func kernelFor(shared core.Core, view *core.ScopedCore) core.Core {
	if view == nil {
		return shared
	}
	return view
}

// loadTenantIdentities 读各面板的身份。只有一个面板时，读不到就是启动失败（与此前一致）；
// 有多个时，某个面板的身份不可用只跳过它、记 Error，不拖垮别的面板；全都不可用才失败。
// 两个面板的身份相同（同一台服务器报两遍）或 tag 前缀碰撞，是配置错误，直接失败。
func loadTenantIdentities(specs []panelSpec, log *slog.Logger) ([]*tenant, error) {
	var tenants []*tenant
	var firstErr error
	for _, spec := range specs {
		id, err := panel.LoadIdentity(spec.IdentityDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				err = fmt.Errorf("还没接入面板：先运行 pandora-native enroll --panel <host:port> --ca-sha256 <指纹> --token-file <文件>（身份目录 %s）", spec.IdentityDir)
			} else {
				err = fmt.Errorf("身份目录不可用: %w", err)
			}
			if len(specs) == 1 {
				return nil, err
			}
			log.Error("面板身份加载失败，跳过这个面板", "panel_name", spec.Name, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		tenants = append(tenants, &tenant{spec: spec, identity: id})
	}
	if len(tenants) == 0 {
		return nil, firstErr
	}
	servers := map[string]string{}
	prefixes := map[string]string{}
	for _, t := range tenants {
		if other, dup := servers[t.identity.ServerID()]; dup {
			return nil, fmt.Errorf("面板 %s 与 %s 用的是同一个身份（server id %s）：同一台服务器会被报两遍，每个面板要各自 enroll", t.spec.Name, other, t.identity.ServerID())
		}
		servers[t.identity.ServerID()] = t.spec.Name
		prefix := core.TagScopePrefix(t.identity.ServerID())
		if other, dup := prefixes[prefix]; dup {
			return nil, fmt.Errorf("面板 %s 与 %s 的内核标签前缀碰撞（%s），请重新 enroll 其中一个", t.spec.Name, other, prefix)
		}
		prefixes[prefix] = t.spec.Name
	}
	return tenants, nil
}

// certSources 把多个面板各自的证书管理拼成内核用的一个来源。内核只有一个证书来源，而同一个域名可能
// 被不止一个面板要（各自申请了一张）：取到期最晚的那张。
type certSources []core.CertSource

func (s certSources) Certificate(identifier string) (*tls.Certificate, bool) {
	var best *tls.Certificate
	for _, src := range s {
		cert, ok := src.Certificate(identifier)
		if !ok {
			continue
		}
		if best == nil || notAfter(cert).After(notAfter(best)) {
			best = cert
		}
	}
	return best, best != nil
}

func notAfter(cert *tls.Certificate) time.Time {
	if cert == nil || cert.Leaf == nil {
		return time.Time{}
	}
	return cert.Leaf.NotAfter
}

// certSourceFor 是内核该用的证书来源：一个面板时就是它的管理器本身，多个时拼起来；没有管理器返回 nil。
func certSourceFor(tenants []*tenant) core.CertSource {
	var sources certSources
	for _, t := range tenants {
		if t.certs != nil {
			sources = append(sources, t.certs)
		}
	}
	switch len(sources) {
	case 0:
		return nil
	case 1:
		return sources[0]
	}
	return sources
}

// shutdownTarget 是关停时要收尾的一个面板。
type shutdownTarget struct {
	name     string
	srv      *node.Server
	loopDone <-chan struct{}
	// view 为空表示独占内核（单面板）：交出的流量表原样给它。
	view *core.ScopedCore
	// drainDir 是主循环超时未退出时落盘尾流量的目录（可选）。
	drainDir string
}

// shutdownTenants 是退出顺序：关内核并取走最后一轮流量（在途连接此时把流量入账）与等各面板主循环停下并行；
// 然后各面板并行地把属于自己的那份流量交给自己的面板、等确认。流量按 tag 前缀拆分，别的面板的流量一条都不会报到这个面板。
//
// 原先是先报、再关内核，在途连接的流量每次重启都丢。给足时限但不无限等：面板不可达时死等会让 systemd
// 最终强杀（TimeoutStopSec=30s：内核排空 5 秒 + 强制关闭至多 3 秒 + 最后一次上报至多 10 秒，留出余量）。
func shutdownTenants(log *slog.Logger, kernel core.Core, targets []shutdownTarget) {
	drained := map[string][]core.UserTraffic{}
	haveDrained := false
	drainDone := make(chan struct{})
	if d, ok := kernel.(trafficDrainer); ok {
		haveDrained = true
		go func() {
			defer close(drainDone)
			out, err := d.CloseAndDrainTraffic()
			if err != nil {
				log.Warn("关停内核时有入站没关干净", "err", err)
			}
			drained = out
		}()
	} else {
		close(drainDone)
	}

	// 内核关停不碰节点状态；主循环此刻若还在调内核，只会拿到「已关闭」错误。各面板共用同一个 5 秒时限。
	expired := make(chan struct{})
	limit := time.AfterFunc(5*time.Second, func() { close(expired) })
	defer limit.Stop()
	stopped := make([]bool, len(targets))
	for i, t := range targets {
		select {
		case <-t.loopDone:
			stopped[i] = true
		case <-expired:
		}
	}
	<-drainDone

	finalCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, t := range targets {
		traffic := drained
		if t.view != nil {
			traffic = t.view.Filter(drained)
		}
		if !stopped[i] {
			// 主循环还没停（卡在某个内核调用里），不能和它并发动节点状态。
			// 若已从内核排空出尾流量且配置了落盘目录，则持久化待下次启动续报，避免静默丢流量。
			if haveDrained && t.drainDir != "" && hasNonEmptyTraffic(traffic) {
				if err := node.PersistDrain(t.drainDir, traffic); err != nil {
					log.Warn("主循环未在时限内停下，尾流量落盘失败", "panel_name", t.name, "err", err)
				} else {
					log.Warn("主循环未在时限内停下，已将尾流量落盘待下次上报", "panel_name", t.name)
				}
				continue
			}
			log.Warn("主循环未在时限内停下，跳过最后一次上报", "panel_name", t.name)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.srv.Shutdown(finalCtx, traffic, haveDrained)
		}()
	}
	wg.Wait()
	if !haveDrained {
		_ = kernel.Close()
	}
}

func hasNonEmptyTraffic(m map[string][]core.UserTraffic) bool {
	for _, rows := range m {
		if len(rows) > 0 {
			return true
		}
	}
	return false
}
