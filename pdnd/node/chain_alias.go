package node

// 入口链式组（面板配置文档的 chain 段）：每个用户对每个成员编号多一个别名账号。
// 别名的 UUID 由（用户 UUID、组 ID、编号）派生，ID 仍是本人，所以流量、限速、设备数都记在本人名下；
// 认到别名的连接带着编号（core.User.ChainCode → route.Meta.ChainCode），面板下发的 chain_code 路由据此选落地出站。
// 派生算法与面板 subscription/render.ChainCredential 相同，两边各有一张相同的向量表（chain_alias_test.go），改一边改另一边。

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
)

// chainState 是当前生效的链式组：组 ID 与成员编号（升序）；零值表示没有链式。
type chainState struct {
	group string
	codes []int
}

// chainCredential 派生成员别名凭据（标准 UUID 字符串，版本 8）。
func chainCredential(userUUID, group string, code int) string {
	mac := hmac.New(sha256.New, []byte(strings.ToLower(strings.TrimSpace(userUUID))))
	mac.Write([]byte("pandora-chain-v1\x00" + strings.ToLower(strings.TrimSpace(group)) + "\x00" + strconv.Itoa(code)))
	b := mac.Sum(nil)[:16]
	b[6] = b[6]&0x0f | 0x80
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// parseChain 读配置文档的 chain 段；没有这个键是零值。
func parseChain(cfg map[string]any) (chainState, error) {
	raw, ok := cfg["chain"]
	if !ok || raw == nil {
		return chainState{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return chainState{}, fmt.Errorf("chain 必须是对象")
	}
	group, _ := m["group_id"].(string)
	if strings.TrimSpace(group) == "" {
		return chainState{}, fmt.Errorf("chain 缺少 group_id")
	}
	members, ok := m["members"].([]any)
	if !ok {
		return chainState{}, fmt.Errorf("chain.members 必须是数组")
	}
	st := chainState{group: strings.TrimSpace(group)}
	for i, item := range members {
		mm, ok := item.(map[string]any)
		if !ok {
			return chainState{}, fmt.Errorf("chain.members[%d] 必须是对象", i)
		}
		code, ok := confnum.Int(mm["code"])
		if !ok || code <= 0 {
			return chainState{}, fmt.Errorf("chain.members[%d].code 必须是正整数", i)
		}
		if !slices.Contains(st.codes, code) {
			st.codes = append(st.codes, code)
		}
	}
	slices.Sort(st.codes)
	if len(st.codes) == 0 {
		return chainState{}, nil
	}
	return st, nil
}

func (c chainState) alias(u core.User, code int) core.User {
	u.UUID = chainCredential(u.UUID, c.group, code)
	u.ChainCode = code
	u.ChainGroup = c.group
	return u
}

// expand 返回 users 加上它们的全部别名（本人在前）；没有链式时原样返回同一个切片。
func (c chainState) expand(users []core.User) []core.User {
	if len(c.codes) == 0 || len(users) == 0 {
		return users
	}
	out := make([]core.User, 0, len(users)*(1+len(c.codes)))
	for _, u := range users {
		out = append(out, u)
		if u.UUID == "" {
			continue
		}
		for _, code := range c.codes {
			out = append(out, c.alias(u, code))
		}
	}
	return out
}

// expandCredentials 返回凭据列表加上它们的全部别名凭据（删用户时用）。
func (c chainState) expandCredentials(uuids []string) []string {
	if len(c.codes) == 0 || len(uuids) == 0 {
		return uuids
	}
	out := make([]string, 0, len(uuids)*(1+len(c.codes)))
	for _, id := range uuids {
		out = append(out, id)
		for _, code := range c.codes {
			out = append(out, chainCredential(id, c.group, code))
		}
	}
	return out
}

// switchChain 把内核里的别名账号从当前状态换到 next（入站不重建时用）。先删后加；成功后才记下新状态。
func (n *Node) switchChain(next chainState, users []core.User) error {
	add, del := diffAliases(n.chain, next, users)
	if len(del) > 0 {
		if err := n.kernel.DelUsers(n.tag, del); err != nil {
			return err
		}
	}
	if len(add) > 0 {
		if err := n.kernel.AddUsers(n.tag, add); err != nil {
			return err
		}
	}
	n.chain = next
	return nil
}

// diffAliases 算出从 old 换成 next 之后，要给 users 增删的别名：组 ID 变了整套换，否则只动编号差集。
func diffAliases(old, next chainState, users []core.User) (add []core.User, del []string) {
	for _, u := range users {
		if u.UUID == "" {
			continue
		}
		if old.group != next.group {
			for _, code := range old.codes {
				del = append(del, chainCredential(u.UUID, old.group, code))
			}
			for _, code := range next.codes {
				add = append(add, next.alias(u, code))
			}
			continue
		}
		for _, code := range old.codes {
			if !slices.Contains(next.codes, code) {
				del = append(del, chainCredential(u.UUID, old.group, code))
			}
		}
		for _, code := range next.codes {
			if !slices.Contains(old.codes, code) {
				add = append(add, next.alias(u, code))
			}
		}
	}
	return add, del
}
