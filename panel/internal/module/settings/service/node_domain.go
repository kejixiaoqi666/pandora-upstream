package service

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// 通信域名：节点连面板用的域名（安装命令里的下载地址与 gRPC 地址、节点端一键安装路径 /pdnd/ 只在它上面开放）。
// 域名分工（用户 2026-11-03 定）：官网（site.url）只给用户与后台，订阅域名只给订阅拉取，通信域名只给节点；
// 三个都没单独设时，全部是安装时配置的 public_base_url，分工不起作用。
// 后台存的 domain.node 优先，空就回落配置值；只收 scheme://host[:port]，格式规则与主域名相同，但不做连通核对
// （它不该回应官网的接口）。

const (
	keyNodeURL          = "domain.node" // string，通信域名 scheme://host[:port]，空 = 用配置的 public_base_url
	auditNodeURLChanged = "domain.node_changed"
	nodeURLTTL          = 30 * time.Second
	nodeURLLoadTimeout  = 2 * time.Second
)

// nodeURLState 是通信域名的进程内快照。
type nodeURLState struct {
	mu  sync.Mutex
	gen uint64
	val *string // 库里存的值（已规整）；nil = 还没读
	exp time.Time
}

// NodeURL 返回当前生效的通信域名（不带末尾 /）：后台设了用它，否则用配置的 public_base_url；都没有时为空。
// 读快照（本进程的写提交后立即失效，别的进程最多晚 nodeURLTTL）；读库失败时回落配置值并 Warn。
func (s *Service) NodeURL(ctx context.Context) string {
	if v := s.nodeURLStored(ctx); v != "" {
		return v
	}
	return strings.TrimRight(s.su.fallback, "/")
}

// NodeURLStored 是后台存的通信域名（空 = 用配置值），给后台显示。
func (s *Service) NodeURLStored(ctx context.Context) string { return s.nodeURLStored(ctx) }

func (s *Service) nodeURLStored(ctx context.Context) string {
	st := &s.nu
	st.mu.Lock()
	if st.val != nil && s.now().Before(st.exp) {
		v := *st.val
		st.mu.Unlock()
		return v
	}
	gen := st.gen
	st.mu.Unlock()

	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeURLLoadTimeout)
	defer cancel()
	vals, err := s.store.Values(lctx, []string{keyNodeURL})
	if err != nil {
		plog.From(ctx).Warn("settings: 读通信域名失败，按配置的 public_base_url", zap.Error(err))
		return ""
	}
	v := ""
	if raw, err := decodeOr(vals, keyNodeURL, ""); err == nil {
		if norm, msg := normalizeSiteURL(raw, s.su.dev); msg == "" {
			v = norm
		}
	}
	if v == "" {
		if raw, _ := decodeOr(vals, keyNodeURL, ""); raw != "" {
			plog.From(ctx).Warn("settings: 通信域名的值非法，按空", zap.String("key", keyNodeURL))
		}
	}
	st.mu.Lock()
	if st.gen == gen {
		st.val = &v
		st.exp = s.now().Add(nodeURLTTL)
	}
	st.mu.Unlock()
	return v
}

func (s *Service) invalidateNodeURL() {
	s.nu.mu.Lock()
	s.nu.gen++
	s.nu.val = nil
	s.nu.mu.Unlock()
}

// SetDomains 保存「通信」页（POST /v1/settings/domains）：通信域名与传输优先序给了哪项改哪项，两项一起给时在同一个事务里，
// 一项不合规两项都不写。字段错误标在请求的字段名上（node_url、transport_order），两项都错时一起回。
func (s *Service) SetDomains(ctx context.Context, nodeURL *string, transportOrder *[]string) error {
	fields := map[string]string{}
	if nodeURL != nil {
		if _, msg := normalizeSiteURL(*nodeURL, s.su.dev); msg != "" {
			fields["node_url"] = msg
		}
	}
	if transportOrder != nil {
		if msg := validateNodeTransportOrder(normalizeTransportOrder(*transportOrder)); msg != "" {
			fields["transport_order"] = msg
		}
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if nodeURL != nil {
			if err := s.SetNodeURL(ctx, *nodeURL); err != nil {
				return err
			}
		}
		if transportOrder != nil {
			return s.SetNodeTransportOrder(ctx, *transportOrder)
		}
		return nil
	})
}

// SetNodeURL 保存通信域名；空串 = 恢复用安装时的地址。格式不对回 422 fields.node_url。没变化不写不审计。
func (s *Service) SetNodeURL(ctx context.Context, raw string) error {
	norm, msg := normalizeSiteURL(raw, s.su.dev)
	if msg != "" {
		return errs.Invalid(map[string]string{"node_url": msg})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, []string{keyNodeURL})
		if err != nil {
			return err
		}
		old, _ := decodeOr(vals, keyNodeURL, "")
		if old == norm {
			return nil
		}
		if err := s.writeChanges(ctx, []change{{key: keyNodeURL, value: norm}}); err != nil {
			return err
		}
		eff := func(v string) string {
			if v != "" {
				return v
			}
			return strings.TrimRight(s.su.fallback, "/")
		}
		if err := s.writeAudit(ctx, auditNodeURLChanged, auditResourceSettings, map[string]any{
			"group":            "domains",
			"before":           old,
			"after":            norm,
			"effective_before": eff(old),
			"effective_after":  eff(norm),
		}); err != nil {
			return err
		}
		tx.AfterCommit(ctx, "settings:node_url_saved", func(context.Context) { s.invalidateNodeURL() })
		return nil
	})
}
