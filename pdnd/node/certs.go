package node

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"strings"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
)

// CertManager 是编排层要的证书管理（pdnd/certs.Manager 实现）。nil 表示本机不自动申请证书：acme 节点一律 cert_pending。
type CertManager interface {
	core.CertSource
	Want(wants []core.CertWant) // 整体替换想要的证书集合（标识符加验证方式），非阻塞
	Status(id string) core.CertStatus
	Updates() <-chan string // 某标识符换上了新证书
	Purge() error           // 删掉账户与全部证书（Tombstone）
}

// acmeIdentifier 返回配置文档要的自动申请证书标识符：cert_mode 是 acme 且 cert_identifier 非空时返回规整后的标识符，否则 ""。
func acmeIdentifier(cfg map[string]any) string {
	if core.InboundCertMode(cfg) != core.CertModeACME {
		return ""
	}
	return core.InboundCertIdentifier(cfg)
}

// acmeWant 返回配置文档要的自动申请证书需求（标识符加验证方式）：不是 acme 或没有标识符时标识符为空。
func acmeWant(cfg map[string]any) core.CertWant {
	if acmeIdentifier(cfg) == "" {
		return core.CertWant{}
	}
	return core.InboundCertWant(cfg)
}

// configACMEIdentifier 从 NodeConfig 的原始 JSON 里取 acmeIdentifier（解码失败返回 ""）。
func configACMEIdentifier(nc *nodev1.NodeConfig) string {
	return configACMEWant(nc).Identifier
}

// configACMEWant 从 NodeConfig 的原始 JSON 里取 acmeWant（解码失败返回零值）。
func configACMEWant(nc *nodev1.NodeConfig) core.CertWant {
	if nc == nil {
		return core.CertWant{}
	}
	var cfg map[string]any
	if err := json.Unmarshal(nc.GetConfigJson(), &cfg); err != nil || cfg == nil {
		return core.CertWant{}
	}
	return acmeWant(cfg)
}

// wantCerts 记下 configs 里所有 acme 证书需求（去重、去空），再交给证书管理（syncCertWant）。
// 不论这些节点这次能不能装上，certs 为 nil 时什么都不做。
func (s *Server) wantCerts(configs []*nodev1.NodeConfig) {
	if s.certs == nil {
		return
	}
	s.certWanted = s.certWanted[:0]
	for _, nc := range configs {
		if want := configACMEWant(nc); want.Identifier != "" {
			s.certWanted = append(s.certWanted, want)
		}
	}
	s.syncCertWant()
}

// syncCertWant 把「最近一份配置要的 ∪ 在服务的旧配置在用的」证书需求整体交给 Manager.Want。
// 后一半不能少：新配置换了证书名字而新证书还没到时，旧配置继续服务，它的证书得照常续期、不进闲置回收
// （certs 审查 M1）；新配置装上、旧名字不再有人用时再调一次，旧证书才开始闲置计时。
// 同一个标识符被几份配置要时，新配置在前、先登记，旧配置里重复的标识符不再重复登记。
func (s *Server) syncCertWant() {
	if s.certs == nil {
		return
	}
	seen := make(map[string]struct{}, len(s.certWanted))
	wants := make([]core.CertWant, 0, len(s.certWanted))
	add := func(want core.CertWant) {
		if want.Identifier == "" {
			return
		}
		if _, dup := seen[want.Identifier]; dup {
			return
		}
		seen[want.Identifier] = struct{}{}
		wants = append(wants, want)
	}
	for _, want := range s.certWanted {
		add(want)
	}
	for _, nodeID := range s.order {
		if n := s.nodes[nodeID]; n != nil && n.started {
			add(acmeWant(n.activeConfig))
		}
	}
	s.certs.Want(wants)
}

// certPrecheck 在装入站之前检查：acme 节点的证书还没到时返回 *core.CertPendingError，不碰内核；
// Detail 填 Manager.Status 里最近一次失败的 ErrorCode（有 ErrorDetail 时为 "code: detail"）。
// 非 acme 节点或证书已在：返回 nil。
func (n *Node) certPrecheck(cfg map[string]any) error {
	id := acmeIdentifier(cfg)
	if id == "" {
		return nil
	}
	if n.certs != nil {
		if _, ok := n.certs.Certificate(id); ok {
			return nil
		}
		st := n.certs.Status(id)
		detail := st.ErrorCode
		if st.ErrorCode != "" && st.ErrorDetail != "" {
			detail = st.ErrorCode + ": " + st.ErrorDetail
		} else if detail == "" && st.ErrorDetail != "" {
			detail = st.ErrorDetail
		}
		return &core.CertPendingError{Identifier: id, Detail: detail}
	}
	return &core.CertPendingError{Identifier: id}
}

// onCertReady 在主循环收到 Manager.Updates() 的 id 时调用：所有因这个标识符 cert_pending 的节点立刻重装（不等台账退避）。
func (s *Server) onCertReady(id string) {
	for _, nodeID := range s.order {
		n := s.nodes[nodeID]
		if n == nil {
			continue
		}
		if n.failed == nil || n.failed.cfg == nil || configACMEIdentifier(n.failed.cfg) != id {
			continue
		}
		var pending *core.CertPendingError
		if !errors.As(n.lastApplyErr, &pending) {
			continue
		}
		s.tryInstall(n, n.failed.cfg)
		s.flushUsersAck(n)
	}
	s.publishApplied()
}

// certStatus 是心跳里这个节点的 NodeRuntime.cert。
func (n *Node) certStatus() *nodev1.CertStatus {
	var pending *core.CertPendingError
	if n.failed != nil && n.failed.cfg != nil && errors.As(n.lastApplyErr, &pending) {
		id := configACMEIdentifier(n.failed.cfg)
		if id == "" {
			return nil
		}
		if n.certs == nil {
			return &nodev1.CertStatus{Identifier: id}
		}
		return certStatusProto(id, n.certs.Status(id))
	}
	if n.started && n.activeConfig != nil {
		if id := acmeIdentifier(n.activeConfig); id != "" {
			if n.certs == nil {
				return &nodev1.CertStatus{Identifier: id}
			}
			return certStatusProto(id, n.certs.Status(id))
		}
		if !n.fileCertNotAfter.IsZero() {
			return &nodev1.CertStatus{NotAfterUnix: n.fileCertNotAfter.Unix()}
		}
	}
	return nil
}

// certExpired 报告节点在服务的证书是否已过期。
func (n *Node) certExpired(now time.Time) bool {
	if !n.started || n.activeConfig == nil {
		return false
	}
	if id := acmeIdentifier(n.activeConfig); id != "" {
		if n.certs == nil {
			return false
		}
		st := n.certs.Status(id)
		if st.NotAfter.IsZero() {
			return false
		}
		return !now.Before(st.NotAfter)
	}
	if n.fileCertNotAfter.IsZero() {
		return false
	}
	return !now.Before(n.fileCertNotAfter)
}

// fileCertNotAfter 按内核同样的规则读 file 模式配置的证书对（tls.LoadX509KeyPair，内核热换证书也是它加载成功才换），
// 取叶子证书的 NotAfter；不是 file 模式、没有路径或加载失败时返回 false。
func fileCertNotAfter(cfg map[string]any) (time.Time, bool) {
	if core.InboundCertMode(cfg) == core.CertModeACME {
		return time.Time{}, false
	}
	certPath, _ := cfg["cert_path"].(string)
	keyPath, _ := cfg["key_path"].(string)
	certPath, keyPath = strings.TrimSpace(certPath), strings.TrimSpace(keyPath)
	if certPath == "" || keyPath == "" {
		return time.Time{}, false
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || pair.Leaf == nil {
		return time.Time{}, false
	}
	return pair.Leaf.NotAfter, true
}

// refreshFileCertNotAfter 在每次心跳前重读在服务配置的手填证书：内核在文件换了以后会热换证书
// （kernel/inbound_cert_reload.go），只在装配置时读一次的话，心跳会一直报旧证书的到期时间、到点误报 cert_expired。
// 跟内核换不换同一个口径：读不出、证书与私钥对不上时保留上一次的值；新的一对已过期、而上一次的还有效时也保留
// （内核这时继续用还有效的旧证书）。内核最多每 60 秒查一次文件，心跳可能比内核早一个间隔报新证书。
func (n *Node) refreshFileCertNotAfter(now time.Time) {
	if !n.started || n.activeConfig == nil {
		return
	}
	notAfter, ok := fileCertNotAfter(n.activeConfig)
	if !ok {
		return
	}
	if !now.Before(notAfter) && !n.fileCertNotAfter.IsZero() && now.Before(n.fileCertNotAfter) {
		return
	}
	n.fileCertNotAfter = notAfter
}

// certStatusProto 把证书管理报的状态转成心跳字段：零值时间转 0，其余 Unix 秒；标识符以配置文档里的为准。
func certStatusProto(id string, st core.CertStatus) *nodev1.CertStatus {
	out := &nodev1.CertStatus{
		Identifier:  id,
		ErrorCode:   st.ErrorCode,
		ErrorDetail: st.ErrorDetail,
	}
	if !st.NotAfter.IsZero() {
		out.NotAfterUnix = st.NotAfter.Unix()
	}
	if !st.NextAttempt.IsZero() {
		out.NextAttemptUnix = st.NextAttempt.Unix()
	}
	return out
}
