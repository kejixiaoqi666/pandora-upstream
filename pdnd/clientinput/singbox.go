package clientinput

import (
	"errors"

	"github.com/aegispanel/nodeagent/outbound"
)

type singboxNode struct {
	Tag        string `json:"tag"`
	Type       string `json:"type"`
	Server     string `json:"server"`
	ServerPort uint16 `json:"server_port"`
	Password   string `json:"password"`
	TLS        *struct {
		Enabled    bool   `json:"enabled"`
		ServerName string `json:"server_name"`
		Insecure   bool   `json:"insecure"`
	} `json:"tls"`
	Pandora *extensions `json:"pandora"`
}

func decodeSingbox(b []byte) (Node, error) {
	var v singboxNode
	if err := strictJSON(b, &v); err != nil {
		return Node{}, err
	}
	if v.TLS == nil || !v.TLS.Enabled {
		return Node{}, errors.New("HY3 需要显式启用 TLS")
	}
	c := outbound.HY3Config{Server: v.Server, ServerPort: v.ServerPort, Password: v.Password, ServerName: v.TLS.ServerName, Insecure: v.TLS.Insecure}
	if v.Pandora != nil {
		v.Pandora.apply(&c)
	}
	return nodeWithSettings(v.Tag, v.Type, c)
}
