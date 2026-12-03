package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/route"
)

// 分流规则集：面板把大列表（geoip / geosite 展开后的网段与域名）按内容摘要单独下发（RuleSets 消息），
// 配置文档只写 rule_sets: {名字: 摘要}。同一摘要本机只存一份、只编译一次，多个节点共用；
// 这样同一台服务器上几个节点引用同一份大列表时，全量 ServerConfig 不会因为重复携带而超过单帧上限。
//
// 落盘：<cache_dir>/rulesets/<摘要>.json 存原字节（摘要按原字节算），冷启动时缓存的配置靠它装得上。
// 清理只在流断开、冷启动与吊销时做（下一条流的 Hello 报剩下的），流内不删：面板在一条流里认为节点已有的规则集，
// 节点不能在同一条流里把它删掉，否则面板不会再发。
// 缺规则集（没收到、收到的内容与摘要不符、超过上限、落盘的文件坏了）时配置报 rule_set_missing，
// 面板据此把引用到的规则集当成节点没有、重发一遍（面板 session_rule_sets.go），收到后立即重装。

// reasonRuleSetMissing 是配置引用的规则集本机没有（或本机那份坏了）的原因码，面板按它重发规则集。
const reasonRuleSetMissing = "rule_set_missing"

var ruleSetDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// errRuleSetNotPersisted 表示规则集已收下、可用，但没能落盘（下次收到同一份时再写）。
var errRuleSetNotPersisted = errors.New("规则集没能落盘")

type ruleSetStore struct {
	dir string // 空串不落盘（没配 cache_dir、测试）

	// compiled 只在主循环里读写。
	compiled map[string]*route.RuleSet

	// haveMu 保护 have：Hello 在会话 goroutine 里读本机已有的摘要。
	haveMu sync.Mutex
	have   []string
}

func newRuleSetStore(root string) *ruleSetStore {
	st := &ruleSetStore{compiled: make(map[string]*route.RuleSet)}
	if root != "" {
		st.dir = filepath.Join(root, "rulesets")
	}
	st.refreshHave()
	return st
}

func (st *ruleSetStore) path(sha string) string { return filepath.Join(st.dir, sha+".json") }

// put 核对摘要、编译（含大小上限）、落盘。内容不对返回错误，不影响已有的规则集。
// 落盘失败时照样留在内存里（本进程照用），返回包着 errRuleSetNotPersisted 的错误；落盘的文件不在时每次 put 都补写，
// 所以面板下一条流重发（Hello 只报落盘的）时会补上，冷启动不会一直缺。
func (st *ruleSetStore) put(sha string, content []byte) error {
	sha = strings.ToLower(sha)
	if !ruleSetDigest.MatchString(sha) {
		return errors.New("规则集摘要不是 64 位小写 hex")
	}
	if contentDigest(content) != sha {
		return errors.New("规则集内容与摘要不符")
	}
	if st.compiled[sha] == nil {
		rs, err := route.CompileRuleSet(content)
		if err != nil {
			return err
		}
		st.compiled[sha] = rs
	}
	if st.dir != "" {
		if _, err := os.Stat(st.path(sha)); err == nil {
			return nil
		}
		err := os.MkdirAll(st.dir, 0o700)
		if err == nil {
			err = panel.WriteFileAtomic(st.path(sha), content, 0o600)
		}
		if err != nil {
			return fmt.Errorf("%w: %v", errRuleSetNotPersisted, err)
		}
	}
	st.refreshHave()
	return nil
}

// get 取已编译的规则集：内存里没有就从落盘读回（冷启动），都没有或落盘的坏了返回 reasonRuleSetMissing。
func (st *ruleSetStore) get(sha string) (*route.RuleSet, error) {
	// 摘要拼进落盘路径（还会删坏文件），这里自己核格式，不只靠调用方：防 ../ 之类的值读写别处的文件
	if !ruleSetDigest.MatchString(sha) {
		return nil, errors.New("规则集摘要不是 64 位小写 hex")
	}
	if rs := st.compiled[sha]; rs != nil {
		return rs, nil
	}
	missing := &applyError{reason: reasonRuleSetMissing, err: fmt.Errorf("规则集 %s 本机还没有", shortDigest(sha))}
	if st.dir == "" {
		return nil, missing
	}
	content, err := os.ReadFile(st.path(sha))
	if err != nil {
		return nil, missing
	}
	rs, err := route.CompileRuleSet(content)
	if err != nil || contentDigest(content) != sha {
		// 落盘的坏了：删掉，按没有处理（面板会重发）
		_ = os.Remove(st.path(sha))
		st.refreshHave()
		return nil, missing
	}
	st.compiled[sha] = rs
	return rs, nil
}

// retain 只留 keep 里的规则集（内存与落盘）。只在流断开、冷启动与吊销时调用，理由见文件头。
func (st *ruleSetStore) retain(keep map[string]bool) {
	for sha := range st.compiled {
		if !keep[sha] {
			delete(st.compiled, sha)
		}
	}
	if st.dir != "" {
		entries, _ := os.ReadDir(st.dir)
		for _, e := range entries {
			if sha, ok := strings.CutSuffix(e.Name(), ".json"); !ok || !keep[sha] {
				_ = os.Remove(filepath.Join(st.dir, e.Name()))
			}
		}
	}
	st.refreshHave()
}

// refreshHave 重建 Hello 要报的摘要列表：有落盘时报落盘的，否则报内存里的。
func (st *ruleSetStore) refreshHave() {
	var have []string
	if st.dir != "" {
		entries, _ := os.ReadDir(st.dir)
		for _, e := range entries {
			if sha, ok := strings.CutSuffix(e.Name(), ".json"); ok && ruleSetDigest.MatchString(sha) {
				have = append(have, sha)
			}
		}
	} else {
		for sha := range st.compiled {
			have = append(have, sha)
		}
	}
	slices.Sort(have)
	st.haveMu.Lock()
	st.have = have
	st.haveMu.Unlock()
}

// RuleSetsHave 返回本机已有的规则集摘要（Hello 用），并发安全。
func (s *Server) RuleSetsHave() []string {
	s.ruleSets.haveMu.Lock()
	defer s.ruleSets.haveMu.Unlock()
	return slices.Clone(s.ruleSets.have)
}

// onRuleSets 收下面板发来的规则集；有节点因为缺规则集没装上的，立即重试（不等退避）。
func (s *Server) onRuleSets(msg *nodev1.RuleSets) {
	got := 0
	for _, item := range msg.GetSets() {
		if err := s.ruleSets.put(item.GetSha256(), item.GetContent()); errors.Is(err, errRuleSetNotPersisted) {
			s.log.Warn("规则集已收下，但没能落盘（冷启动时要等面板重发）", "摘要", shortDigest(item.GetSha256()), "err", err)
		} else if err != nil {
			s.log.Warn("面板下发的规则集收不下", "摘要", shortDigest(item.GetSha256()), "err", err)
			continue
		}
		got++
	}
	if got == 0 {
		return
	}
	now := s.clock()
	for _, n := range s.nodes {
		if f := n.failed; f != nil && f.reason == reasonRuleSetMissing {
			f.nextRetry = now
		}
	}
}

// pruneRuleSets 只留在服务或待重试的配置引用的规则集。
func (s *Server) pruneRuleSets() {
	keep := make(map[string]bool)
	for _, n := range s.nodes {
		for _, sha := range ruleSetRefs(n.activeConfig) {
			keep[sha] = true
		}
		if n.failed != nil && n.failed.cfg != nil {
			if cfg, err := decodeConfigJSON(n.failed.cfg.GetConfigJson()); err == nil {
				for _, sha := range ruleSetRefs(cfg) {
					keep[sha] = true
				}
			}
		}
	}
	s.ruleSets.retain(keep)
}

// parseRuleSets 读配置文档的 rule_sets（名字 → 摘要），从本机取已编译的规则集。没有这个键返回 nil。
func parseRuleSets(cfg map[string]any, st *ruleSetStore) (map[string]*route.RuleSet, error) {
	raw, present := cfg["rule_sets"]
	if !present {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("rule_sets 必须是对象")
	}
	out := make(map[string]*route.RuleSet, len(m))
	for name, v := range m {
		sha, ok := v.(string)
		if !ok || strings.TrimSpace(name) == "" || !ruleSetDigest.MatchString(sha) {
			return nil, fmt.Errorf("rule_sets 的 %q 必须是规则集摘要（64 位小写 hex）", name)
		}
		if st == nil {
			return nil, &applyError{reason: reasonRuleSetMissing, err: errors.New("本机没有规则集存储")}
		}
		rs, err := st.get(sha)
		if err != nil {
			return nil, err
		}
		out[name] = rs
	}
	return out, nil
}

// ruleSetRefs 取配置文档引用的规则集摘要（格式不对的忽略，装配置时会报错）。
func ruleSetRefs(cfg map[string]any) []string {
	m, _ := cfg["rule_sets"].(map[string]any)
	out := make([]string, 0, len(m))
	for _, v := range m {
		if sha, ok := v.(string); ok && ruleSetDigest.MatchString(sha) {
			out = append(out, sha)
		}
	}
	return out
}

func shortDigest(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
