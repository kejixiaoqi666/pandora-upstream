package service

// 入口节点配置文档里的链式部分，三处：
//   - chain = {group_id, members: [{code}]}：节点端据此给每个用户按（用户 UUID、组、编号）派生成员凭据当别名账号，
//     别名与本人同一个 uid（用量照记本人），认到哪个编号的凭据，连接就带着这个编号；
//   - outbounds 里每个成员一个 shadowsocks 出站 chain-<编号>（server、server_port、method、password），password 是
//     SIP023 多用户写法 base64(iPSK):base64(uPSK)，iPSK 是链路节点的服务端身份密钥，uPSK 由链路服务账号 UUID 派生（chain_link.go）；
//   - routes 最前面每个成员一条 {outbound: chain-<编号>, matcher: {chain_code: <编号>}}，压过后台配的规则。
// 组或成员停用、链路没开通的成员不出现；没有成员时三处都不加。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// ss2022UserPSKInfo 与订阅渲染、节点端派生用户密钥的前缀一致（三处同值）。
const ss2022UserPSKInfo = "pandora/ss2022/user-psk/v1"

func ss2022UserPSK(proxyUUID string, keyLen int) []byte {
	h := sha256.New()
	h.Write([]byte(ss2022UserPSKInfo))
	h.Write([]byte{0})
	h.Write([]byte(strings.ToLower(proxyUUID)))
	return h.Sum(nil)[:keyLen]
}

// chainLinkPassword 是入口连某条链路用的客户端密码 base64(iPSK):base64(uPSK)。
func chainLinkPassword(d PSKDeriver, linkNodeID uuid.UUID) (string, error) {
	keyLen, _ := protocol.SS2022KeyLen(chainLinkCipher)
	user, err := chainLinkUserUUID(d, linkNodeID)
	if err != nil {
		return "", err
	}
	ipsk := ss2022ServerPSK(d, linkNodeID, chainLinkCipher, keyLen)
	return base64.StdEncoding.EncodeToString(ipsk) + ":" + base64.StdEncoding.EncodeToString(ss2022UserPSK(user.String(), keyLen)), nil
}

// applyChainSections 给入口节点的文档加 chain 段并重算摘要。docs 是同一台服务器的文档；
// 某个入口算不出 chain（没装配派生器）时把它记进 bad（节点 id → 原因），由调用方当跳过处理。
func applyChainSections(docs []NodeConfigDoc, entries map[uuid.UUID][]repo.ChainEntryRow, d PSKDeriver) (bad map[uuid.UUID]string, err error) {
	for i := range docs {
		rows := entries[docs[i].NodeID]
		if len(rows) == 0 {
			continue
		}
		members := make([]any, 0, len(rows))
		outs := make([]any, 0, len(rows))
		routes := make([]any, 0, len(rows))
		var failed error
		for _, r := range rows {
			pw, perr := chainLinkPassword(d, r.LinkNodeID)
			if perr != nil {
				failed = perr
				break
			}
			tag := "chain-" + strconv.Itoa(r.Code)
			members = append(members, map[string]any{"code": r.Code})
			outs = append(outs, map[string]any{"tag": tag, "type": "shadowsocks", "settings": map[string]any{
				"server": r.Host, "server_port": r.LinkPort, "method": chainLinkCipher, "password": pw,
			}})
			routes = append(routes, map[string]any{"outbound": tag, "matcher": map[string]any{"chain_code": r.Code}})
		}
		if failed != nil {
			if bad == nil {
				bad = map[uuid.UUID]string{}
			}
			bad[docs[i].NodeID] = fmt.Sprintf("节点 %s 的链式组凭据生成失败: %v", docs[i].NodeID, failed)
			continue
		}
		var cfg map[string]json.RawMessage
		if err := json.Unmarshal(docs[i].JSON, &cfg); err != nil {
			return nil, err
		}
		if err := mergeChainRouting(cfg, outs, routes); err != nil {
			return nil, err
		}
		chain, err := json.Marshal(map[string]any{"group_id": rows[0].GroupID.String(), "members": members})
		if err != nil {
			return nil, err
		}
		cfg["chain"] = chain
		body, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		docs[i].JSON = body
		sum := sha256.Sum256(body)
		docs[i].SHA256 = hex.EncodeToString(sum[:])
	}
	return bad, nil
}

// mergeChainRouting 把成员出站接到文档已有的出站后面，成员路由放在已有路由前面；文档没有 final 时补 direct。
func mergeChainRouting(cfg map[string]json.RawMessage, outs, routes []any) error {
	decode := func(key string) ([]any, error) {
		raw, ok := cfg[key]
		if !ok {
			return nil, nil
		}
		var list []any
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("文档的 %s 不是数组: %w", key, err)
		}
		return list, nil
	}
	oldOuts, err := decode("outbounds")
	if err != nil {
		return err
	}
	oldRoutes, err := decode("routes")
	if err != nil {
		return err
	}
	outJSON, err := json.Marshal(append(oldOuts, outs...))
	if err != nil {
		return err
	}
	routeJSON, err := json.Marshal(append(append([]any{}, routes...), oldRoutes...))
	if err != nil {
		return err
	}
	cfg["outbounds"], cfg["routes"] = outJSON, routeJSON
	if _, ok := cfg["final"]; !ok {
		cfg["final"] = json.RawMessage(`"direct"`)
	}
	return nil
}

// chainEntriesByNode 读这批节点里是入口的链式成员，按入口节点分组。
func (s *Service) chainEntriesByNode(ctx context.Context, nodeIDs []uuid.UUID) (map[uuid.UUID][]repo.ChainEntryRow, error) {
	rows, err := s.repo.ChainEntries(ctx, nodeIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]repo.ChainEntryRow)
	for _, r := range rows {
		out[r.EntryNodeID] = append(out[r.EntryNodeID], r)
	}
	return out, nil
}
