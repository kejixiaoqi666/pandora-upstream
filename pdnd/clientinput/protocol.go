package clientinput

import (
	"encoding/json"
	"errors"

	"github.com/aegispanel/nodeagent/internal/jsoncheck"
	"github.com/aegispanel/nodeagent/outbound"
)

func nodeWithSettings(name, typ string, settings any) (Node, error) {
	wire, err := json.Marshal(settings)
	if err != nil {
		return Node{}, errors.New("节点参数无法编码")
	}
	return Node{Name: name, Type: typ, Settings: wire}, nil
}

type protocolExtension struct {
	Version  int             `json:"version"`
	Settings json.RawMessage `json:"settings"`
}

// decodeProtocolExtension只认显式的本产品扩展，不从第三方原生字段猜测安全参数。
func decodeProtocolExtension(format string, wire []byte) (Node, error) {
	// null不能经过强类型解码后静默变成零值或缺省设置。
	if err := jsoncheck.ObjectNoNull(wire); err != nil {
		return Node{}, err
	}
	var name, typ string
	var extension *protocolExtension
	if format == "sing-box" {
		var value struct {
			Tag     string             `json:"tag"`
			Type    string             `json:"type"`
			Pandora *protocolExtension `json:"pandora"`
		}
		if err := strictJSON(wire, &value); err != nil {
			return Node{}, err
		}
		name, typ, extension = value.Tag, value.Type, value.Pandora
	} else {
		var value struct {
			Name    string             `json:"name"`
			Type    string             `json:"type"`
			Pandora *protocolExtension `json:"pandora"`
		}
		if err := strictJSON(wire, &value); err != nil {
			return Node{}, err
		}
		name, typ, extension = value.Name, value.Type, value.Pandora
	}
	if extension == nil || extension.Version != 1 {
		return Node{}, errors.New("节点扩展版本不支持")
	}
	switch typ {
	case "fless":
		var settings outbound.FlessConfig
		if err := strictJSON(extension.Settings, &settings); err != nil {
			return Node{}, err
		}
		return nodeWithSettings(name, typ, settings)
	case "fraw":
		var settings outbound.FrawConfig
		if err := strictJSON(extension.Settings, &settings); err != nil {
			return Node{}, err
		}
		return nodeWithSettings(name, typ, settings)
	default:
		return Node{}, errors.New("节点扩展协议不支持")
	}
}
