package protocol

import (
	"encoding/json"
	"strings"
)

// 校验也走翻译，不重写校验器。
//
// validateKernelShape 是四百多行逐协议的严格解码：REALITY 的必填项、
// XHTTP 各参数的取值范围、ShadowTLS 的握手服务器、Hysteria2 的超时格式，
// 还有拒绝未知字段和重复键。这些是经过验证的资产，为了换一批字段名把它
// 重写一遍，风险远大于收益——校验写松了不会报错，只会让一份错配置顺利
// 保存下去，等到用户连不上才发现。
//
// 所以和下发那边同一个做法：管理端收 xboard 形状，翻译成内核形状再交给
// 原来的校验器，最后把错误里的字段名映射回 xboard 名，否则表单标不到红。
//
//	管理端输入（xboard 名）
//	   ↓ toKernelConfig
//	内核形状  →  validateKernelShape（一字未改）
//	   ↓ 错误字段名反向映射
//	返回给表单（xboard 名）

// validateForm 校验管理端提交的 xboard 形状协议配置（Validate 的实现）。
func validateForm(nodeType string, port int, raw json.RawMessage) (int, map[string]string) {
	canonical := CanonicalType(nodeType)
	// 未配置协议的草稿：不校验配置体（与 validateKernelShape 对空类型的口径一致）。
	if canonical == "" {
		return 0, map[string]string{}
	}

	// 大小、重复键、是不是 JSON 对象，这三项必须在**原始输入**上查。
	//
	// 翻译过程会重新序列化，重复键在那一步就被静默丢掉一个了；等到翻译
	// 之后再查，永远查不出来。而重复键恰恰是最需要拦的——
	// {"cipher":"aes-128-gcm","cipher":"none"} 这种输入，两个解析器可能
	// 取到不同的那一个。
	if len(raw) == 0 || len(raw) > 16*1024 {
		return 0, map[string]string{"protocol_config": "协议配置必须是 16 KiB 以内的 JSON 对象"}
	}
	if err := rejectDuplicateJSONKeys(raw); err != nil {
		return 0, map[string]string{"protocol_config": "协议配置不能包含重复字段"}
	}

	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil || stored == nil {
		return 0, map[string]string{"protocol_config": "协议配置必须是 JSON 对象"}
	}

	formFields := map[string]string{}
	if canonical == "fless" {
		// 附加入口的表单形状只在翻译补齐之前看得到
		flessFormProblems(stored, formFields)
	}
	kernelShape := toKernelConfig(canonical, stored)
	// 客户端提示（SNI、跳过证书校验）不归内核校验器管：它是严格解码，见到
	// 不认识的键就拒。先剥出来单独校验，剩下的再交给它。
	hintFields := takeClientTLSHints(canonical, kernelShape)
	// 证书验证方式与 DNS 凭据（cert_challenge / dns_provider / dns_env）同理：只给节点端证书管理用。
	challengeFields, _ := takeCertChallenge(canonical, kernelShape)
	// 客户端专属参数（client_*）同理，只给订阅渲染用。
	for key, msg := range takeClientParams(canonical, kernelShape) {
		challengeFields[key] = msg
	}
	// 节点总带宽是所有协议通用的编排层参数，节点端 NativeCore 读，不归各协议的严格解码。
	for key, msg := range takeBandwidthLimit(kernelShape) {
		challengeFields[key] = msg
	}
	// 监听 IP 是所有协议通用的编排层参数，节点端编排层读，不归各协议的严格解码。
	for key, msg := range takeListenIP(kernelShape) {
		challengeFields[key] = msg
	}
	for key, msg := range formFields {
		challengeFields[key] = msg
	}
	kernelRaw, err := json.Marshal(kernelShape)
	if err != nil {
		return 0, map[string]string{"protocol_config": "协议配置无法序列化"}
	}

	version, fields := validateKernelShape(nodeType, port, kernelRaw)
	fields = renameErrorFieldsToXboard(canonical, fields)
	if len(hintFields) > 0 || len(challengeFields) > 0 || canonical == "anytls" {
		if fields == nil {
			fields = map[string]string{}
		}
		for key, msg := range hintFields {
			fields[key] = msg
		}
		for key, msg := range challengeFields {
			fields[key] = msg
		}
		requireAnyTLSCertificate(canonical, kernelShape, fields)
	}
	return version, fields
}

// clientTLSHintProtocols 是 schema 里开放了 tls_settings.server_name /
// tls_settings.allow_insecure 的协议。vless / vmess 只在普通 TLS（tls=1）时用它；
// REALITY 的 SNI 走 reality_settings.server_name。
var clientTLSHintProtocols = map[string]bool{
	"trojan": true, "hysteria2": true, "hy3": true, "fraw": true, "tuic": true, "anytls": true, "naive": true,
	"vless": true, "vmess": true,
}

// takeClientTLSHints 从内核形状里取走客户端 TLS 提示并校验，返回错误字段。
//
// 错误键直接用表单路径（tls_settings.*）：这两个键不在内核校验器的字段表里，
// 走不了 renameErrorFieldsToXboard 的逆向映射。
func takeClientTLSHints(nodeType string, kernelShape map[string]any) map[string]string {
	if !clientTLSHintProtocols[nodeType] {
		return nil
	}
	fields := map[string]string{}
	if raw, ok := kernelShape["server_name"]; ok {
		delete(kernelShape, "server_name")
		name, isString := raw.(string)
		switch {
		case !isString:
			fields["protocol_config.tls_settings.server_name"] = "SNI 必须是字符串"
		case name == "":
		case len(name) > 253 || strings.TrimSpace(name) != name || !validServerName(name):
			fields["protocol_config.tls_settings.server_name"] = "SNI 必须是有效的 IP 或 ASCII 主机名"
		}
	}
	if raw, ok := kernelShape["allow_insecure"]; ok {
		delete(kernelShape, "allow_insecure")
		allow, isBool := raw.(bool)
		if !isBool {
			fields["protocol_config.tls_settings.allow_insecure"] = "必须是 true 或 false"
		} else if allow {
			mode, _ := kernelShape["cert_mode"].(string)
			if strings.EqualFold(strings.TrimSpace(mode), CertModeACME) {
				fields["protocol_config.tls_settings.allow_insecure"] = "自动申请的证书是受信任的，不需要也不允许跳过证书校验"
			}
		}
	}
	return fields
}

// requireAnyTLSCertificate 要求 AnyTLS 必须配证书（含 cert_mode=acme 自动申请）。
//
// 节点端在没有 cert_path 时以明文起 AnyTLS（pdnd/kernel/anytls.go），而
// mihomo、sing-box 等所有客户端都强制 TLS：这样的节点存得进去、起得来，
// 却谁都连不上。在保存时拦住，比让用户对着「超时」排查强。
func requireAnyTLSCertificate(nodeType string, kernelShape map[string]any, fields map[string]string) {
	if nodeType != "anytls" {
		return
	}
	if sec, _ := kernelShape["security"].(string); strings.EqualFold(strings.TrimSpace(sec), "reality") {
		return
	}
	mode, _ := kernelShape["cert_mode"].(string)
	if strings.EqualFold(strings.TrimSpace(mode), CertModeACME) || strings.EqualFold(strings.TrimSpace(mode), CertModeSelf) {
		return
	}
	cert, _ := kernelShape["cert_path"].(string)
	key, _ := kernelShape["key_path"].(string)
	if strings.TrimSpace(cert) == "" {
		if _, taken := fields["protocol_config.cert_path"]; !taken {
			fields["protocol_config.cert_path"] = "AnyTLS 必须提供证书：客户端一律强制 TLS，明文 AnyTLS 谁都连不上"
		}
	}
	if strings.TrimSpace(key) == "" {
		if _, taken := fields["protocol_config.key_path"]; !taken {
			fields["protocol_config.key_path"] = "AnyTLS 必须提供私钥路径"
		}
	}
}

// kernelToXboardField 是 xboardRename 的逆表，按协议缓存。
//
// 逆表在包初始化时从正表推出来，不手写第二份：两份表迟早会漂移，而漂移
// 的表现是「表单某个字段永远标不到红」——用户看到保存失败却不知道哪里错。
var kernelToXboardField = func() map[string]map[string]string {
	out := make(map[string]map[string]string, len(xboardRename))
	for nodeType, table := range xboardRename {
		inverse := make(map[string]string, len(table))
		for xboardName, kernelName := range table {
			// 多个 xboard 字段映射到同一个内核字段时（network_settings.host
			// 和 network_settings.headers.Host 都指向 host），逆向只能挑一个。
			// 取字典序最小的那个，至少保证结果稳定、不随 map 遍历顺序变。
			if prev, taken := inverse[kernelName]; !taken || xboardName < prev {
				inverse[kernelName] = xboardName
			}
		}
		out[nodeType] = inverse
	}
	return out
}()

// renameErrorFieldsToXboard 把校验错误里的内核字段名换回管理端看到的名字。
//
// 内核名带下划线的是摊平后的路径（network_settings_path），要还原成点号
// 形式（network_settings.path）——表单是按点号路径定位输入框的。
func renameErrorFieldsToXboard(nodeType string, fields map[string]string) map[string]string {
	if len(fields) == 0 {
		return fields
	}
	inverse := kernelToXboardField[nodeType]
	if len(inverse) == 0 {
		return fields
	}
	out := make(map[string]string, len(fields))
	for key, msg := range fields {
		// 校验器的错误键带 protocol_config. 前缀，逆表按裸的内核名查。以前直接拿
		// 带前缀的键去查，一个也查不到：short_ids、server_names、fingerprint 这些
		// 与表单叶子名不同的字段，错误永远落不到输入框上，只能弹一条 toast。
		bare, prefixed := strings.CutPrefix(key, "protocol_config.")
		if xboardName, ok := inverse[bare]; ok {
			renamed := unflattenFieldPath(xboardName)
			if prefixed {
				renamed = "protocol_config." + renamed
			}
			out[renamed] = msg
			continue
		}
		out[key] = msg
	}
	return out
}

// unflattenFieldPath 把 network_settings_headers_Host 还原成
// network_settings.headers.Host。
//
// 只在已知容器前缀处断开，不是见下划线就断：内核字段里 up_mbps、
// short_ids 这些本来就带下划线，无差别替换会得到 up.mbps 这种表单
// 根本找不到的路径。
func unflattenFieldPath(flat string) string {
	for container := range xboardContainers {
		prefix := container + "_"
		if len(flat) > len(prefix) && flat[:len(prefix)] == prefix {
			return container + "." + unflattenFieldPath(flat[len(prefix):])
		}
	}
	return flat
}
