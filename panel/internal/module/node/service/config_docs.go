package service

// 节点配置文档。
//
// 文档形状：协议字段经 protocol.KernelConfig 摊平在顶层；必有 server_port、protocol（只进摘要）；
// shadowsocks 2022 方法有 password（base64 服务端身份密钥）；入口链式组的入口节点有 chain 段（chain_config.go）；有生效路由时才有 outbounds、routes、final；
// 路由用了 geoip / geosite 条件时改写成 rule_set 引用并有 rule_sets（名字 → 摘要，rule_sets.go）。JSON 用 json.Marshal(map) 确定性编码（键排序、无多余空白）。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

var configDocReservedKeys = []string{
	"server_port", "protocol",
	"outbounds", "routes", "final", "rule_sets",
	"chain", "ech_keys", "cert_identifier", "cert_pem", "key_pem",
}

// ServerConfigs 一次算出这些服务器上每个该跑的节点（repo.ServedOnServerCond）的生效配置文档：
// 服务器 id → 文档（按节点 id 升序）。只给下发路径用（配置纪元轮询、建流对齐）：不存在或已删除的服务器不在结果里；
// 单个节点文档出错只跳过该节点并在这里记 ERROR——这份结果会下发出去，被跳过的节点端会停掉其入站。
// 只读路径（节点列表、报表）调 serverConfigsWithSkips，自己处理跳过集合。
func (s *Service) ServerConfigs(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeConfigDoc, error) {
	out, skips, err := s.serverConfigsWithSkips(ctx, serverIDs)
	if err != nil {
		return nil, err
	}
	for nodeID, sk := range skips {
		if sk.Hold {
			// 暂缓不是配置错误：带一条 Hold 文档，会话沿用这个节点上一份文档，别的节点照常（heldDocsLocked）
			out[sk.ServerID] = append(out[sk.ServerID], NodeConfigDoc{NodeID: nodeID, Hold: true})
			continue
		}
		plog.From(ctx).Error("节点配置文档生成失败，本次下发不含该节点，节点端将停掉其入站直到配置修好",
			zap.String("server_id", sk.ServerID.String()),
			zap.String("node_id", nodeID.String()),
			zap.String("err", sk.Reason))
	}
	return out, nil
}

// configSkip 是一个因文档生成失败被跳过的节点：所在服务器与错误摘要。
// Hold 为真是暂缓（规则集要的数据还没备好）：只读路径显示「暂缓下发」与原因（configSkipState），下发路径给 Hold 文档，只冻住这个节点。
type configSkip struct {
	ServerID uuid.UUID
	Reason   string
	Hold     bool
}

// serverConfigsWithSkips 同 ServerConfigs，但不记日志，额外返回被跳过的节点（节点 id → 跳过原因）。
func (s *Service) serverConfigsWithSkips(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeConfigDoc, map[uuid.UUID]configSkip, error) {
	out, skips, _, err := s.serverConfigsBuild(ctx, serverIDs)
	return out, skips, err
}

// serverConfigsBuild 是 serverConfigsWithSkips 的本体，另返回入口节点的链式路由没生效的原因（入口节点 id → 原因，chain_route.go）。
func (s *Service) serverConfigsBuild(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeConfigDoc, map[uuid.UUID]configSkip, map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID][]NodeConfigDoc)
	skips := make(map[uuid.UUID]configSkip)
	notes := make(map[uuid.UUID]string)
	if len(serverIDs) == 0 {
		return out, skips, notes, nil
	}
	ids := slices.Clone(serverIDs)
	slices.SortFunc(ids, compareUUID)
	ids = slices.Compact(ids)

	rows, err := s.repo.ConfigNodes(ctx, ids)
	if err != nil {
		return nil, nil, nil, err
	}

	var nodeIDs []uuid.UUID
	for _, row := range rows {
		if row.NodeID != nil {
			nodeIDs = append(nodeIDs, *row.NodeID)
		}
	}

	layersByNode := map[uuid.UUID][]routingLayer{}
	if len(nodeIDs) > 0 {
		layersByNode, _, err = s.nodeRoutingLayers(ctx, nodeIDs)
		if err != nil {
			return nil, nil, nil, err
		}
	}

	var echByNode map[uuid.UUID][]echDocKey
	var echBad map[uuid.UUID]string
	if len(nodeIDs) > 0 {
		echByNode, echBad, err = s.echDocKeys(ctx, nodeIDs)
		if err != nil {
			return nil, nil, nil, err
		}
	} else {
		echByNode = map[uuid.UUID][]echDocKey{}
		echBad = map[uuid.UUID]string{}
	}

	selfByNode := map[uuid.UUID]selfCertDoc{}
	if len(nodeIDs) > 0 {
		var selfBad map[uuid.UUID]string
		selfByNode, selfBad, err = s.selfCertDocs(ctx, nodeIDs)
		if err != nil {
			return nil, nil, nil, err
		}
		for id, reason := range selfBad {
			echBad[id] = reason
		}
	}

	out, skips = assembleServerConfigs(rows, layersByNode, echByNode, echBad, s.psk, selfByNode)
	// 入口节点的 chain 段（链式组成员的链路参数）
	if len(nodeIDs) > 0 {
		entries, err := s.chainEntriesByNode(ctx, nodeIDs)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(entries) > 0 {
			routeGroups, err := s.chainRouteGroups(ctx, entries)
			if err != nil {
				return nil, nil, nil, err
			}
			resolve := s.ruleSetResolverFor(ctx)
			for serverID, docs := range out {
				// 规则集的能力门在取数据之前判（同 withRuleSets）：不支持的服务器不去取，原因写「版本不支持」而不是「数据没备好」
				serverResolve := func(kind, value string) (RuleSetData, error) {
					if !s.featureSupported(serverID, FeatureRuleSets) {
						return RuleSetData{}, errRuleSetsUnsupported
					}
					return resolve(kind, value)
				}
				gate := func(d NodeConfigDoc) string { return s.docFeatureProblem(serverID, d.JSON) }
				bad, routeNotes, err := applyChainSections(docs, entries, s.psk, chainRouteEnv{groups: routeGroups, resolve: serverResolve, gate: gate,
					outboundProto: s.featureSupported(serverID, FeatureOutboundProto)})
				if err != nil {
					return nil, nil, nil, err
				}
				for id, n := range routeNotes {
					notes[id] = n
				}
				if len(bad) == 0 {
					continue
				}
				kept := docs[:0]
				for _, d := range docs {
					if reason, isBad := bad[d.NodeID]; isBad {
						skips[d.NodeID] = configSkip{ServerID: serverID, Reason: reason}
						continue
					}
					kept = append(kept, d)
				}
				out[serverID] = kept
			}
		}
	}
	s.applyRuleSets(ctx, out, skips)
	// 能力门：三协议，以及出站组、出站源 IP、监听 IP、按需嗅探（app_protocol 条件，routing_send_through.go 的 docFeatureProblem）。
	// 服务器不是每台在线机器都支持就不下发这个节点，记为跳过（后台显示原因），存储不变
	for serverID, docs := range out {
		kept := docs[:0]
		for _, d := range docs {
			reason := ""
			if !s.protoSupported(serverID, d.NodeType, d.JSON) {
				reason = nodeProtoUnsupportedMsg
			} else {
				reason = s.docFeatureProblem(serverID, d.JSON)
			}
			if reason == "" {
				kept = append(kept, d)
				continue
			}
			skips[d.NodeID] = configSkip{ServerID: serverID, Reason: reason}
		}
		out[serverID] = kept
	}
	// 降级门（端口跳跃、节点总带宽）：服务器不是每台在线机器都支持时，去掉这些键照常下发，存储不变。
	// 不记为跳过：跳过会让这台服务器的全部机器停掉这个入站，降级只是少了这项功能。
	for serverID, docs := range out {
		hop := s.hy2HopSupported(serverID)
		bandwidth := s.featureSupported(serverID, FeatureBandwidthLimit)
		for i := range docs {
			var drop []string
			if !hop && (docs[i].NodeType == "hysteria2" || docs[i].NodeType == "hy3") {
				drop = append(drop, "hop_ports", "hop_interval")
			}
			if !bandwidth {
				drop = append(drop, protocol.BandwidthLimitKey)
			}
			if err := dropDocKeys(&docs[i], drop...); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	return out, skips, notes, nil
}

// FeatureBandwidthLimit 是节点端认配置文档顶层 bandwidth_limit_mbps（节点总带宽）的能力名，与 pdnd `panel/types.go` 同值。
// 旧节点端非严格入站会忽略它（照旧不限），fless / fraw 严格入站会整份拒收，所以服务器不是每台在线机器都支持时下发前去掉。
const FeatureBandwidthLimit = "bandwidth_limit_v1"

// dropDocKeys 去掉文档顶层的这些键，有键被去掉时摘要按实际发出的字节重算。文档是 json.Marshal(map) 的确定性编码，
// 没动的键重新编码后字节不变。
func dropDocKeys(d *NodeConfigDoc, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(d.JSON, &cfg); err != nil {
		return err
	}
	dropped := false
	for _, k := range keys {
		if _, ok := cfg[k]; ok {
			delete(cfg, k)
			dropped = true
		}
	}
	if !dropped {
		return nil
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	d.JSON = b
	sum := sha256.Sum256(b)
	d.SHA256 = hex.EncodeToString(sum[:])
	return nil
}

// assembleServerConfigs 按读到的行组装每台服务器的配置文档（按节点 id 升序）。一个节点的文档生成失败只跳过这个节点，
// 记进返回的跳过集合（节点 id → 所在服务器与错误摘要），不让整批失败：建流对齐与配置纪元都是一批服务器一起算，
// 一台节点的坏配置不能让同批其他服务器都拿不到配置。
// 被跳过的节点不在这次下发的文档里，节点端会按文档集合停掉它的入站，直到配置修好；后台列表把它显示为失败。
func assembleServerConfigs(rows []repo.ConfigNodeRow, layersByNode map[uuid.UUID][]routingLayer, echByNode map[uuid.UUID][]echDocKey, echBad map[uuid.UUID]string, psk PSKDeriver, selfByNode map[uuid.UUID]selfCertDoc) (map[uuid.UUID][]NodeConfigDoc, map[uuid.UUID]configSkip) {
	out := make(map[uuid.UUID][]NodeConfigDoc)
	skips := make(map[uuid.UUID]configSkip)
	for _, row := range rows {
		out[row.ServerID] = []NodeConfigDoc{}
	}

	for _, row := range rows {
		if row.NodeID == nil {
			continue
		}
		nodeType := ""
		if row.NodeType != nil {
			nodeType = *row.NodeType
		}
		port := 0
		if row.ServerPort != nil {
			port = *row.ServerPort
		}
		host := ""
		if row.ServerHost != nil {
			host = *row.ServerHost
		}
		protoCfg := ""
		if row.ProtocolConfig != nil {
			protoCfg = *row.ProtocolConfig
		}
		if reason, skip := echBad[*row.NodeID]; skip {
			skips[*row.NodeID] = configSkip{ServerID: row.ServerID, Reason: reason}
			continue
		}
		layers := layersByNode[*row.NodeID]
		ech := echByNode[*row.NodeID]
		var self *selfCertDoc
		if c, ok := selfByNode[*row.NodeID]; ok {
			self = &c
		}
		doc, err := buildNodeConfigDoc(*row.NodeID, nodeType, port, host, protoCfg, layers, ech, psk, self)
		if err != nil {
			skips[*row.NodeID] = configSkip{ServerID: row.ServerID, Reason: err.Error()}
			continue
		}
		doc, err = withNodeSpeedLimit(doc, row.SpeedLimitKbps)
		if err != nil {
			skips[*row.NodeID] = configSkip{ServerID: row.ServerID, Reason: err.Error()}
			continue
		}
		out[row.ServerID] = append(out[row.ServerID], doc)
	}

	for sid, list := range out {
		slices.SortFunc(list, func(a, b NodeConfigDoc) int { return compareUUID(a.NodeID, b.NodeID) })
		out[sid] = list
	}
	return out, skips
}

// buildNodeConfigDoc 组装一个节点的配置文档：协议字段经 protocol.KernelConfig 翻译后摊平在顶层，
// 加 server_port（入站端口），shadowsocks 2022 方法加 password（服务端身份密钥，ss2022.go）；acme 证书的节点加 cert_identifier（SNI，没有就用节点地址；节点端按它申请与取证书）；有路由时加 outbounds / routes / final；协议支持且提供了密钥时加 ech_keys。
// routingDocPart 把节点合并后的分流写成配置文档里的 outbounds、routes、final 三个键；没有分流时返回空表。
// 下发（buildNodeConfigDoc）与订阅的能力门（dropFeatureSkipped）共用，两处判断的是同一份分流。
func routingDocPart(nodeID uuid.UUID, layers []routingLayer) (map[string]any, error) {
	outs, routes := mergeRouting(layers)
	if len(outs) == 0 && len(routes) == 0 {
		return map[string]any{}, nil
	}
	obAny := make([]any, 0, len(outs))
	for _, o := range outs {
		var settings any
		if err := json.Unmarshal(o.Settings, &settings); err != nil {
			return nil, fmt.Errorf("节点 %s 出站 %s settings 解码失败: %w", nodeID, o.Tag, err)
		}
		obAny = append(obAny, map[string]any{
			"tag": o.Tag, "type": o.Type, "settings": settings,
		})
	}
	rtAny := make([]any, 0, len(routes))
	for _, r := range routes {
		var matcher any
		if err := json.Unmarshal(r.Matcher, &matcher); err != nil {
			return nil, fmt.Errorf("节点 %s 规则 matcher 解码失败: %w", nodeID, err)
		}
		item := map[string]any{"outbound": r.Outbound, "matcher": matcher}
		// 审计编号旧版节点端会忽略，所以不按 audit_v1 分文档；只有协商了 audit_v1 的流会上报命中
		if r.AuditID > 0 {
			item["audit"] = r.AuditID
		}
		rtAny = append(rtAny, item)
	}
	// 后台没有单独的最终出站设置，没命中规则走内置直连；兜底请用空匹配规则。
	return map[string]any{"outbounds": obAny, "routes": rtAny, "final": "direct"}, nil
}

func buildNodeConfigDoc(nodeID uuid.UUID, nodeType string, port int, host string, protocolConfig string, layers []routingLayer, ech []echDocKey, psk PSKDeriver, self *selfCertDoc) (NodeConfigDoc, error) {
	storedText := protocolConfig
	if strings.TrimSpace(protocolConfig) == "" {
		storedText = "{}"
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(storedText), &stored); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s 的协议配置不是 JSON 对象: %w", nodeID, err)
	}
	if stored == nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s 的协议配置不是 JSON 对象: %w", nodeID, fmt.Errorf("null"))
	}

	doc := protocol.KernelConfig(nodeType, stored)

	// 协议配置不能顶替基础字段、也不能夹带路由；shadowtls 握手端口已由 KernelConfig 折进 server，文档 server_port 永远是入站端口。
	for _, k := range configDocReservedKeys {
		delete(doc, k)
	}
	// 客户端专属参数只给订阅用，不下发到节点
	protocol.StripClientParams(doc)
	// fless、fraw 的入站按白名单严格校验：只给订阅的键（公钥、候选 IP、客户端 SNI）不下发
	protocol.StripSubscriptionOnly(nodeType, doc)
	applyFlessScope(nodeID, nodeType, doc)
	if protocol.CertMode(nodeType, doc) == protocol.CertModeACME {
		id := protocol.CertIdentifier(doc, host)
		if id == "" {
			return NodeConfigDoc{}, fmt.Errorf("节点 %s：自动申请证书需要节点地址或客户端 SNI", nodeID)
		}
		if problem := protocol.CertIdentifierProblem(id); problem != "" {
			return NodeConfigDoc{}, fmt.Errorf("节点 %s：%s", nodeID, problem)
		}
		doc["cert_mode"] = protocol.CertModeACME
		doc["cert_identifier"] = id
		delete(doc, "cert_path")
		delete(doc, "key_path")
		if challenge, _ := doc["cert_challenge"].(string); strings.EqualFold(strings.TrimSpace(challenge), protocol.CertChallengeDNS) {
			if problem := protocol.CertDNSProblem(id); problem != "" {
				return NodeConfigDoc{}, fmt.Errorf("节点 %s：%s", nodeID, problem)
			}
			doc["cert_challenge"] = protocol.CertChallengeDNS
		} else {
			// 没选 dns 就是 HTTP-01：这几个键留着只会让节点端误读，下发前清掉
			delete(doc, "cert_challenge")
			delete(doc, "dns_provider")
			delete(doc, "dns_env")
		}
	} else if protocol.CertMode(nodeType, doc) == protocol.CertModeSelf {
		// 自签：证书与私钥由 assembleServerConfigs 内联（cert_pem / key_pem），不走路径
		doc["cert_mode"] = protocol.CertModeSelf
		if self == nil {
			return NodeConfigDoc{}, fmt.Errorf("节点 %s：cert_mode=self 但还没有自签证书", nodeID)
		}
		doc["cert_pem"] = self.CertPEM
		doc["key_pem"] = self.KeyPEM
		delete(doc, "cert_path")
		delete(doc, "key_path")
		delete(doc, "cert_challenge")
		delete(doc, "dns_provider")
		delete(doc, "dns_env")
	} else {
		// 非 acme（手填路径、不用证书的协议）带着这几个键没有意义，且 dns_env 含凭据，不能多下发一份
		delete(doc, "cert_challenge")
		delete(doc, "dns_provider")
		delete(doc, "dns_env")
	}
	if err := protocol.NormalizeListenIP(doc); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s：%w", nodeID, err)
	}
	if err := applySS2022ServerPSK(psk, nodeID, nodeType, doc); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s: %w", nodeID, err)
	}
	doc["server_port"] = port
	// protocol 只为让摘要区分协议：改了协议、配置原样不变时 SHA 也要变，节点端才会重装；
	// 节点端装入站以 NodeConfig.node_type 为准，不读这个键。
	doc["protocol"] = protocol.CanonicalType(nodeType)

	if len(ech) > 0 && protocol.ECHCapable(nodeType, doc) {
		echAny := make([]any, 0, len(ech))
		for _, k := range ech {
			echAny = append(echAny, map[string]any{
				"config":        base64.StdEncoding.EncodeToString(k.Config),
				"private_key":   base64.StdEncoding.EncodeToString(k.PrivateKey),
				"send_as_retry": k.SendAsRetry,
			})
		}
		doc["ech_keys"] = echAny
	}

	part, err := routingDocPart(nodeID, layers)
	if err != nil {
		return NodeConfigDoc{}, err
	}
	maps.Copy(doc, part)

	body, err := json.Marshal(doc)
	if err != nil {
		return NodeConfigDoc{}, err
	}
	sum := sha256.Sum256(body)
	return NodeConfigDoc{
		NodeID:   nodeID,
		NodeType: protocol.CanonicalType(nodeType),
		JSON:     body,
		SHA256:   hex.EncodeToString(sum[:]),
	}, nil
}

// withNodeSpeedLimit 把节点级限速（每用户上限，kbps）写进配置文档的 speed_limit_kbps 并重算摘要。
// nil（缺省，不限）原样返回，文档与摘要不变：没设限速的节点和旧节点端不受影响。
// fless、fraw 的入站按白名单严格校验，旧节点端收到这个键会拒绝入站，所以只在设了限速时才带。
func withNodeSpeedLimit(doc NodeConfigDoc, kbps *int) (NodeConfigDoc, error) {
	if kbps == nil {
		return doc, nil
	}
	var m map[string]any
	if err := json.Unmarshal(doc.JSON, &m); err != nil {
		return NodeConfigDoc{}, fmt.Errorf("节点 %s 的配置文档不是 JSON 对象: %w", doc.NodeID, err)
	}
	m["speed_limit_kbps"] = *kbps
	body, err := json.Marshal(m)
	if err != nil {
		return NodeConfigDoc{}, err
	}
	sum := sha256.Sum256(body)
	doc.JSON = body
	doc.SHA256 = hex.EncodeToString(sum[:])
	return doc, nil
}
