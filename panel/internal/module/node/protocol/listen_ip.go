package protocol

import (
	"fmt"
	"net/netip"
	"strings"
)

// 入站监听 IP：所有协议通用的可选字段，存 protocol_config（不加列，和朋友那边已部署面板写下的数据同形）。
// 原样进节点配置文档顶层 listen_ip，节点端（pdnd node/config_apply.go 的 listenIPFrom）填进入站监听地址；
// 改它节点端要重建入站。同一台服务器的端口冲突照旧只按端口算，不看监听 IP。
// 服务器上不是每台在线机器都支持时（能力 listen_ip_v1），整个节点不下发并给原因（node/service 的跳过门）；
// 不去键：去键会悄悄退回监听全部地址，换了入口。

// ListenIPKey 是协议配置与节点配置文档里的监听 IP 键。
const ListenIPKey = "listen_ip"

const listenIPHint = "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。"

// withListenIP 给 schema 补上监听 IP：允许的键与说明。
func withListenIP(s Schema) Schema {
	s.AllowedProperties = append(append([]string(nil), s.AllowedProperties...), ListenIPKey)
	hints := cloneStringMap(s.Hints)
	hints[ListenIPKey] = listenIPHint
	s.Hints = hints
	return s
}

// listenIPFields 是监听 IP 在表单里的字段（高级参数，默认折叠）。
func listenIPFields() []FormField {
	return []FormField{{Path: ListenIPKey, Label: "监听 IP", Advanced: true, Placeholder: "留空监听全部地址，如 203.0.113.9"}}
}

// takeListenIP 把监听 IP 从内核形状里取走并校验（不交给各协议的严格解码），返回错误字段（键用表单路径）。
// 口径与节点端 listenIPFrom 一致，另外面板不收 0.0.0.0 / ::：留空就是全部地址，不留两种写法。
func takeListenIP(kernelShape map[string]any) map[string]string {
	raw, present := kernelShape[ListenIPKey]
	if !present {
		return nil
	}
	delete(kernelShape, ListenIPKey)
	if msg := listenIPProblem(raw); msg != "" {
		return map[string]string{"protocol_config." + ListenIPKey: msg}
	}
	return nil
}

// listenIPProblem 返回监听 IP 取值的问题，没问题回空串；null 与空串都算没填。
func listenIPProblem(raw any) string {
	if raw == nil {
		return ""
	}
	text, ok := raw.(string)
	if !ok {
		return "必须是 IP 地址文本"
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	addr, err := netip.ParseAddr(text)
	switch {
	case err != nil || addr.Zone() != "":
		return "要填本机的 IPv4 或 IPv6 地址（不带端口、不带网卡后缀）"
	case addr.Unmap().IsUnspecified():
		return "监听全部地址时留空即可"
	case addr.IsMulticast():
		return "不能是组播地址"
	case addr.Is6() && !addr.Is4In6() && addr.IsLinkLocalUnicast():
		return "不能是 IPv6 链路本地地址（fe80::/10，不带网卡名绑不上）"
	}
	return ""
}

// NormalizeListenIP 规整配置文档顶层的 listen_ip：没填（null、空串）去掉这个键，没设的节点文档逐字节不变；
// 填了写成规范形式（去空白、IPv4 映射地址按 IPv4）。存进来的值保存时校验过，这里还解析不了就报错（这个节点不下发）。
func NormalizeListenIP(doc map[string]any) error {
	raw, present := doc[ListenIPKey]
	if !present {
		return nil
	}
	if msg := listenIPProblem(raw); msg != "" {
		return fmt.Errorf("监听 IP %v：%s", raw, msg)
	}
	text, _ := raw.(string)
	if text = strings.TrimSpace(text); text == "" {
		delete(doc, ListenIPKey)
		return nil
	}
	doc[ListenIPKey] = netip.MustParseAddr(text).Unmap().String()
	return nil
}
