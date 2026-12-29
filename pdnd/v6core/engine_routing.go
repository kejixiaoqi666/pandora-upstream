package v6core

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func routingContent(spec *TranslatedInbound) []byte {
	for _, f := range spec.SecretFiles {
		if f.Flag == "--routing-file" {
			return f.Content
		}
	}
	return nil
}

// 内核只会重读启动时登记的路径。首份配置直连时也预留文件，允许随后原地切换。
func ensureRoutingFile(spec *TranslatedInbound) {
	if spec.Protocol != "tsubasa" && routingContent(spec) == nil {
		spec.SecretFiles = append(spec.SecretFiles, SecretFile{Flag: "--routing-file", Name: "routing.tab", Content: []byte("final\tdirect\n")})
		spec.ConfigHash = hashConfig(spec)
	}
}

func (e *Engine) SetRouting(tag string, routing *core.Routing) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	state := e.inbounds[tag]
	e.mu.Unlock()
	if state == nil {
		return fmt.Errorf("v6core: inbound %q not found", tag)
	}
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	e.mu.Lock()
	p := state.process
	if e.stopping || state.stopping || state.starting || p == nil || !p.alive() {
		e.mu.Unlock()
		return errors.New("v6core: inbound unavailable for routing reload")
	}
	cfg := cloneInbound(state.cfg)
	old := state.spec
	users := usersFromMap(state.users)
	expected := max(1, state.workerDecision.Effective)
	resolved := state.resolved
	e.mu.Unlock()
	// 节点的热更新只传新 Routing。去掉上一次全量下发留下的副本。
	cfg.Raw = maps.Clone(cfg.Raw)
	for _, key := range []string{"outbounds", "routes", "final", "rule_sets"} {
		delete(cfg.Raw, key)
	}
	next, err := TranslateInbound(cfg, routing)
	if err != nil {
		return err
	}
	ensureRoutingFile(next)
	before, after := routingContent(old), routingContent(next)
	if bytes.Equal(before, after) {
		return nil
	}
	_, rendered, err := RenderUsersFile(next, users)
	if err != nil {
		return err
	}
	secrets := e.secretsForInbound(next, resolved, users, rendered)
	p.redactor.SetSecrets(append(secrets, e.secretsForInbound(old, resolved, users, rendered)...))
	if _, err = WriteSecretFileAtomic(state.dir, "routing.tab", after); err != nil {
		return err
	}
	if err = reloadRouting(state, p, expected); err != nil {
		// 回执不全时各 worker 可能分歧，重启只使用已提交的文件。
		_, restoreErr := WriteSecretFileAtomic(state.dir, "routing.tab", before)
		stopErr := p.stop(5 * time.Second)
		return errors.Join(err, restoreErr, stopErr)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	state.cfg, state.routing, state.spec = cfg, routing, next
	p.redactor.SetSecrets(secrets)
	return nil
}

// 每个 worker 先打印路由结果，再打印带来源的用户名单结果。两种都收齐，避免下一轮误收旧确认。
func reloadRouting(state *inboundState, p *childProcess, expected int) error {
	drainReloadChan(state.reloadNotify)
	for len(p.parser.routingAck) > 0 {
		<-p.parser.routingAck
	}
	if err := p.signal(sigHUP); err != nil {
		return err
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	seen := make(map[string]bool)
	routes := 0
	for routes < expected || len(seen) < expected {
		select {
		case ok := <-p.parser.routingAck:
			if !ok {
				return errors.New("v6core: routing rejected")
			}
			routes++
		case result := <-state.reloadNotify:
			if !result.OK {
				return errors.New("v6core: users rejected during routing reload")
			}
			if expected == 1 || result.SourceID != "" {
				seen[result.SourceID] = true
			}
		case <-p.done:
			return errors.New("v6core: child exited during routing reload")
		case <-timer.C:
			return errors.New("v6core: routing reload timed out")
		}
	}
	return nil
}
