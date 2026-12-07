package protocol

import (
	"bytes"
	"encoding/json"
	"testing"
)

// FuzzProtocolValidateAndKernelConfig 对协议校验（含 json.Number、重复键、嵌套对象）与内核配置翻译做模糊测试。
func FuzzProtocolValidateAndKernelConfig(f *testing.F) {
	f.Add("vless", 443, `{"network":"ws","security":"tls","ws_settings":{"path":"/ws"},"tls_settings":{"server_name":"a.example.com"}}`)
	f.Add("hysteria2", 443, `{"up_mbps":100,"down_mbps":200,"bandwidth_limit_mbps":1000,"hop_ports":"20000-20010"}`)
	f.Add("shadowsocks", 8388, `{"cipher":"aes-128-gcm","cipher":"none"}`)
	f.Add("fless", 443, `{"network":"tcp","security":"reality","additional_listeners":[{"port":8443,"listen_ip":"127.0.0.1"}]}`)
	f.Add("fraw", 443, `{"transport":"webrtc"}`)

	f.Fuzz(func(t *testing.T, nodeType string, port int, rawStr string) {
		if len(rawStr) > 32*1024 {
			return
		}
		raw := json.RawMessage(rawStr)
		_, _ = Validate(nodeType, port, raw)
		_ = Warnings(nodeType, raw)
		_ = Redact(raw)
		_ = ListenL4(nodeType, raw)

		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var m map[string]any
		if dec.Decode(&m) == nil && m != nil {
			_ = KernelConfig(nodeType, m)
		}
	})
}
