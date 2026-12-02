package protocol

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
)

// preserveSecrets 修的是 R78：读接口按名字抹掉敏感键，前端拿
// 抹过的配置改一个普通字段再整体 PATCH 回来，库里的密钥就被清空了。
//
// 规则与 Redact 严格对称——它删哪条路径，这里就只补哪条路径：
//   - 请求里缺席的敏感键，从库里同一路径补回；
//   - 请求里给了的（哪怕是空串或 null）一律以请求为准，显式清空仍然可行；
//   - 普通键不补：缺席就是删除，与整体替换的原语义一致；
//   - 数组只在两边长度相同时按下标对齐往里走，长度变了无法判断谁是谁，不补；
//   - 挂在开关上的密钥（secretGates）只在开关没变时补：关掉 mKCP 掩码的请求
//     自然不带口令，补回去反而撞上「没有启用加密掩码时不应填密码」；
//     DNS-01 的凭据同理，改回 HTTP-01 或换了托管商的请求不该把旧凭据带回来。
//
// 没有任何东西要补时原样返回请求字节，不做重编码。请求本身带重复键时也
// 原样返回，交给后面的协议校验拒掉——先解码成 map 会让后一个值悄悄盖掉
// 前一个，重复键就再也查不出来了。
func preserveSecrets(stored, incoming json.RawMessage) (json.RawMessage, error) {
	if len(stored) == 0 || len(incoming) == 0 || rejectDuplicateJSONKeys(incoming) != nil {
		return incoming, nil
	}
	storedValue, err := decodeJSONNumber(stored)
	if err != nil {
		// 库里的旧配置读不出来就没有可补的东西，不能因此挡住管理员修配置。
		return incoming, nil
	}
	incomingValue, err := decodeJSONNumber(incoming)
	if err != nil {
		return incoming, nil
	}
	if !restoreRedactedKeys(storedValue, incomingValue) {
		return incoming, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(incomingValue); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// secretGates 记录「只在某个同级开关成立时才有意义」的密钥：键是敏感键名
// （小写），值是同一对象里的开关键。任一开关在请求里缺席或值变了，就不补。
var secretGates = map[string][]string{
	"mask_password": {"mask"},
	"dns_env":       {"cert_challenge", "dns_provider"},
}

// decodeJSONNumber 保留数字原文：float64 往返会把大整数改掉。
func decodeJSONNumber(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func restoreRedactedKeys(stored, incoming any) bool {
	changed := false
	switch s := stored.(type) {
	case map[string]any:
		in, ok := incoming.(map[string]any)
		if !ok {
			return false
		}
		for key, storedChild := range s {
			incomingChild, present := in[key]
			lower := strings.ToLower(key)
			if _, sensitive := sensitiveProtocolKey[lower]; sensitive {
				if !present && gateUnchanged(s, in, lower) {
					in[key] = storedChild
					changed = true
				}
				continue
			}
			if present && restoreRedactedKeys(storedChild, incomingChild) {
				changed = true
			}
		}
	case []any:
		in, ok := incoming.([]any)
		if !ok || len(in) != len(s) {
			return false
		}
		for i := range s {
			if restoreRedactedKeys(s[i], in[i]) {
				changed = true
			}
		}
	}
	return changed
}

func gateUnchanged(stored, incoming map[string]any, secret string) bool {
	for _, gate := range secretGates[secret] {
		was, hadGate := stored[gate]
		now, hasGate := incoming[gate]
		if !hadGate || !hasGate || !reflect.DeepEqual(was, now) {
			return false
		}
	}
	return true
}
