package clientinput

import (
	"errors"

	"github.com/aegispanel/nodeagent/outbound"
)

type mihomoNode struct {
	Name           string      `json:"name"`
	Type           string      `json:"type"`
	Server         string      `json:"server"`
	Port           uint16      `json:"port"`
	Password       string      `json:"password"`
	SNI            string      `json:"sni"`
	SkipCertVerify bool        `json:"skip-cert-verify"`
	UDP            *bool       `json:"udp"`
	Pandora        *extensions `json:"pandora"`
}

func decodeMihomo(b []byte) (Node, error) {
	var v mihomoNode
	if err := strictJSON(b, &v); err != nil {
		return Node{}, err
	}
	if v.UDP != nil && !*v.UDP {
		return Node{}, errors.New("HY3 导入暂不支持禁用 UDP 的语义")
	}
	c := outbound.HY3Config{Server: v.Server, ServerPort: v.Port, Password: v.Password, ServerName: v.SNI, Insecure: v.SkipCertVerify}
	if v.Pandora != nil {
		v.Pandora.apply(&c)
	}
	return nodeWithSettings(v.Name, v.Type, c)
}
