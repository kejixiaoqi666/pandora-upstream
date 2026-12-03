// Package protocols 是节点协议的单一事实源：协议名单、每个协议的传输与安全能力、
// DNS-01 托管商及其凭据方案。数据是语言无关的 JSON（protocols.json，embed 读入），
// pdnd 的能力矩阵、面板的稳定协议名单与 DNS 托管商表都从这里读，不各存一份；
// 日后别的语言的节点端或客户端直接读同一份 JSON。
//
// 面板的表单 schema（字段、提示、取值范围）与订阅映射还在面板的 protocol / render 包里，
// 每个协议的 schema 必须出现在这里的名单里（面板的测试检查）。
package protocols

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
)

//go:embed protocols.json
var raw []byte

// Protocol 是一个协议的能力描述。
type Protocol struct {
	Name       string   `json:"name"`
	Status     string   `json:"status,omitempty"` // 缺省 stable
	Networks   []string `json:"networks,omitempty"`
	Security   []string `json:"security,omitempty"`
	Features   []string `json:"features,omitempty"`
	Boundaries []string `json:"boundaries,omitempty"`
}

type document struct {
	Protocols    []Protocol            `json:"protocols"`
	DNSProviders map[string][][]string `json:"dns_providers"`
}

var load = sync.OnceValue(func() document {
	var doc document
	if err := json.Unmarshal(raw, &doc); err != nil {
		panic(fmt.Sprintf("protocols.json 损坏: %v", err))
	}
	for i := range doc.Protocols {
		if doc.Protocols[i].Status == "" {
			doc.Protocols[i].Status = "stable"
		}
	}
	return doc
})

// All 返回全部协议（按描述文件里的顺序）的拷贝，调用方可以随意改。
func All() []Protocol {
	var out []Protocol
	for _, p := range load().Protocols {
		p.Networks = append([]string(nil), p.Networks...)
		p.Security = append([]string(nil), p.Security...)
		p.Features = append([]string(nil), p.Features...)
		p.Boundaries = append([]string(nil), p.Boundaries...)
		out = append(out, p)
	}
	return out
}

// Names 返回全部协议名（排序）。
func Names() []string {
	var names []string
	for _, p := range load().Protocols {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	return names
}

// DNSProviders 返回 DNS-01 托管商到凭据方案的映射（拷贝）：值是方案列表，凭据里齐备其中
// 任意一组变量即算够。
func DNSProviders() map[string][][]string {
	src := load().DNSProviders
	out := make(map[string][][]string, len(src))
	for name, schemes := range src {
		copied := make([][]string, len(schemes))
		for i, scheme := range schemes {
			copied[i] = append([]string(nil), scheme...)
		}
		out[name] = copied
	}
	return out
}

// DNSProviderNames 返回 DNS-01 托管商名（排序）。
func DNSProviderNames() []string {
	src := load().DNSProviders
	names := make([]string, 0, len(src))
	for name := range src {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
