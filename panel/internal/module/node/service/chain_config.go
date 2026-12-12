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
	"slices"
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
// 组打开了路由开关时按 chain_route.go 注入路由组；注入不了的照旧原链式，原因记进 notes（入口节点 id → 原因）。
func applyChainSections(docs []NodeConfigDoc, entries map[uuid.UUID][]repo.ChainEntryRow, d PSKDeriver, env chainRouteEnv) (bad, notes map[uuid.UUID]string, err error) {
	notes = map[uuid.UUID]string{}
	for i := range docs {
		rows := entries[docs[i].NodeID]
		if len(rows) == 0 {
			continue
		}
		members := make([]any, 0, len(rows))
		outs := make([]any, 0, len(rows))
		routes := make([]any, 0, len(rows))
		var failed error
		var skipped []string
		for _, r := range rows {
			tag := "chain-" + strconv.Itoa(r.Code)
			if r.External != nil {
				// 外部落地：出站直接用管理员填的（已按 chain_external.go 校验）；坏数据跳过这个成员，别的照常
				ext := parseChainExternal(r.External)
				if ext == nil {
					continue
				}
				if chainExternalNeedsProto(ext.Type) && !env.outboundProto {
					// 入口节点端太旧：跳过这个成员（选它的用户连不上这一条），原因记进 note，别的成员照常
					skipped = append(skipped, strconv.Itoa(r.Code))
					continue
				}
				members = append(members, map[string]any{"code": r.Code})
				outs = append(outs, map[string]any{"tag": tag, "type": ext.Type, "settings": ext.Settings})
				routes = append(routes, map[string]any{"outbound": tag, "matcher": map[string]any{"chain_code": r.Code}})
				continue
			}
			pw, perr := chainLinkPassword(d, r.LinkNodeID)
			if perr != nil {
				failed = perr
				break
			}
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
		chain, err := json.Marshal(map[string]any{"group_id": rows[0].GroupID.String(), "members": members})
		if err != nil {
			return nil, nil, err
		}
		plain, err := chainDoc(docs[i], outs, routes, chain, nil)
		if err != nil {
			return nil, nil, err
		}
		docs[i] = plain
		routed, note, err := applyChainRouteGroups(plain, rows, env)
		if err != nil {
			return nil, nil, err
		}
		docs[i] = routed
		if len(skipped) > 0 {
			skipNote := chainExternalSkipNote(skipped)
			if note != "" {
				note += "；" + skipNote
			} else {
				note = skipNote
			}
		}
		if note != "" {
			notes[docs[i].NodeID] = note
		}
	}
	return bad, notes, nil
}

// applyChainRouteGroups 按成员选的路由组逐个注入（按成员编号首次出现的顺序）；某个路由组注入失败或过不了能力门时
// 跳过它（选它的落地照旧原链式），原因并进 note，别的路由组照常注入。
func applyChainRouteGroups(doc NodeConfigDoc, rows []repo.ChainEntryRow, env chainRouteEnv) (NodeConfigDoc, string, error) {
	var order []uuid.UUID
	membersBy := map[uuid.UUID][]chainRouteMember{}
	for _, r := range rows {
		if r.RouteGroupID == nil {
			continue
		}
		if _, seen := membersBy[*r.RouteGroupID]; !seen {
			order = append(order, *r.RouteGroupID)
		}
		membersBy[*r.RouteGroupID] = append(membersBy[*r.RouteGroupID], chainRouteMember{code: r.Code, off: rulesOffSet(r.RouteRulesOff)})
	}
	var notes []string
	injected := 0
	for _, gid := range order {
		g, ok := env.groups[gid]
		if !ok {
			continue // 组在两次读之间被删了：外键已置空，按没选处理
		}
		var cfg map[string]json.RawMessage
		if err := json.Unmarshal(doc.JSON, &cfg); err != nil {
			return NodeConfigDoc{}, "", err
		}
		rOuts, rRoutes, used, rerr := chainRouteSections(g, chainRoutePrefix(injected), membersBy[gid], docOutboundTags(cfg), env.resolve)
		if rerr != nil {
			notes = append(notes, chainRouteNote(rerr))
			continue
		}
		if len(rRoutes) == 0 {
			continue // 规则都被各落地关掉了：这个路由组不注入
		}
		routed, err := chainDoc(doc, rOuts, rRoutes, nil, used)
		if err != nil {
			return NodeConfigDoc{}, "", err
		}
		if env.gate != nil {
			if reason := env.gate(routed); reason != "" {
				notes = append(notes, chainRouteNotePrefix+reason)
				continue
			}
		}
		doc = routed
		injected++
	}
	slices.Sort(notes)
	return doc, strings.Join(slices.Compact(notes), "；"), nil
}

// chainDoc 在文档上接出站（接在已有出站后面）与规则（放在已有规则前面），chain 非空时写 chain 段，
// 并进用到的规则集，重算摘要；返回新文档，不改入参。
func chainDoc(doc NodeConfigDoc, outs, routes []any, chain json.RawMessage, used map[string]RuleSetData) (NodeConfigDoc, error) {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(doc.JSON, &cfg); err != nil {
		return NodeConfigDoc{}, err
	}
	if err := mergeChainRouting(cfg, outs, routes); err != nil {
		return NodeConfigDoc{}, err
	}
	if chain != nil {
		cfg["chain"] = chain
	}
	doc.RuleSets = slices.Clone(doc.RuleSets)
	if err := mergeDocRuleSets(cfg, &doc, used); err != nil {
		return NodeConfigDoc{}, err
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return NodeConfigDoc{}, err
	}
	doc.JSON = body
	sum := sha256.Sum256(body)
	doc.SHA256 = hex.EncodeToString(sum[:])
	return doc, nil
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
