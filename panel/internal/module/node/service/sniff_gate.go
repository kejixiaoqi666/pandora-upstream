package service

// 按需嗅探的能力门：节点端报了 sniff_v1 才认 app_protocol 匹配器。旧节点端见到不认识的匹配器会整表拒收分流
// （pdnd route.ParseRule 报「不认识的匹配器」），所以用了 app_protocol 的节点与三协议同口径：服务器全部在线机器
// 都报了才下发，否则跳过并写原因（存储不变，能力齐了照常下发）。
// 域名类条件不设门：旧节点端只是不嗅探，按客户端给的目标匹配。

import "encoding/json"

// FeatureSniff 是节点端能按需嗅探、认 app_protocol 匹配器的能力名，与 pdnd `panel/types.go` 同值。
const FeatureSniff = "sniff_v1"

// nodeSniffUnsupportedMsg 是服务器不支持嗅探时给后台看的原因。
const nodeSniffUnsupportedMsg = "这台服务器的节点端版本不支持「应用层协议」分流条件（要求服务器上所有在线机器都升级到支持嗅探的版本）"

// docUsesAppProtocol 报告配置文档的分流规则里有没有 app_protocol 条件；解析不了按没有算（文档是面板自己组装的）。
func docUsesAppProtocol(doc []byte) bool {
	var probe struct {
		Routes []struct {
			Matcher map[string]json.RawMessage `json:"matcher"`
		} `json:"routes"`
	}
	if json.Unmarshal(doc, &probe) != nil {
		return false
	}
	for _, r := range probe.Routes {
		if _, ok := r.Matcher["app_protocol"]; ok {
			return true
		}
	}
	return false
}
