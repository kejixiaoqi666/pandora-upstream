package protocol

import (
	"github.com/aegispanel/nodeapi/protocols"
	"net"
	"regexp"
	"sort"
	"strings"
)

// 自动申请证书的验证方式（协议配置的 cert_challenge，只在 cert_mode=acme 时有意义）：
// http 是 HTTP-01（节点机 80 端口，缺省）；dns 是 DNS-01（节点端经 DNS 托管商 API 写 TXT 记录，
// 不需要 80 端口，也不要求域名解析到节点机；只能给域名申请，不能给 IP）。
const (
	CertChallengeHTTP = "http"
	CertChallengeDNS  = "dns"
)

// DNSProviders 是 DNS-01 支持的托管商，值是「凭据方案」的列表：凭据里齐备其中任意一组变量即算够
// （大多数托管商只有一组；阿里云可用 AccessKey 或 RAM 角色，OVH 有应用密钥、OAuth2、访问令牌三种）。
// 变量名取自 lego v5.5.2 各托管商 NewDNSProvider 的读取逻辑，已逐家核对过源码；
// 可选变量（区域、TTL、传播超时等）不在名单里，管理员想加可以直接填进凭据，只要变量名合规。
//
// 数据来自 nodeapi/protocols 的描述文件（单一事实源）；节点端 pdnd/certs/dnsproviders.go 的 dnsProviders
// 键必须与它一致（节点端的测试检查）。
var DNSProviders = protocols.DNSProviders()

// withDNSChallenge 给能选「自动申请」的协议（Enums 里有 cert_mode 的）补上 DNS-01 的三个属性。
// 集中在这里做而不是写进每个 schema 字面量：八个协议的字面量只在证书这一块完全相同，
// 分散写八份容易漏一份。
func withDNSChallenge(s Schema) Schema {
	if _, ok := s.Enums["cert_mode"]; !ok {
		return s
	}
	s.AllowedProperties = append(append([]string(nil), s.AllowedProperties...), "cert_challenge", "dns_provider", "dns_env")
	enums := make(map[string][]string, len(s.Enums)+2)
	for key, value := range s.Enums {
		enums[key] = value
	}
	enums["cert_challenge"] = []string{CertChallengeHTTP, CertChallengeDNS}
	enums["dns_provider"] = DNSProviderNames()
	s.Enums = enums
	types := make(map[string]string, len(s.PropertyTypes)+1)
	for key, value := range s.PropertyTypes {
		types[key] = value
	}
	types["dns_env"] = "json"
	s.PropertyTypes = types
	s.SensitiveProperties = append(append([]string(nil), s.SensitiveProperties...), "dns_env")
	hints := make(map[string]string, len(s.Hints)+3)
	for key, value := range s.Hints {
		hints[key] = value
	}
	hints["cert_challenge"] = certChallengeHint
	hints["dns_provider"] = dnsProviderHint
	hints["dns_env"] = dnsEnvHint
	s.Hints = hints
	return s
}

// DNSProviderNames 返回支持的托管商名字（排序）。
func DNSProviderNames() []string {
	names := make([]string, 0, len(DNSProviders))
	for name := range DNSProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// dnsCredentialsComplete 报告 env 里是否齐备 schemes 中的某一组变量（值要非空）；schemes 为空视为齐备。
// 返回第二个值是缺失提示：单方案时指出缺哪个变量，多方案时列出各个可选的组合。
func dnsCredentialsComplete(provider string, schemes [][]string, env map[string]any) (bool, string) {
	if len(schemes) == 0 {
		return true, ""
	}
	has := func(name string) bool {
		text, _ := env[name].(string)
		return strings.TrimSpace(text) != ""
	}
	for _, scheme := range schemes {
		complete := true
		for _, name := range scheme {
			if !has(name) {
				complete = false
				break
			}
		}
		if complete {
			return true, ""
		}
	}
	if len(schemes) == 1 {
		for _, name := range schemes[0] {
			if !has(name) {
				return false, "缺少 " + provider + " 必填的凭据：" + name
			}
		}
	}
	options := make([]string, 0, len(schemes))
	for _, scheme := range schemes {
		options = append(options, strings.Join(scheme, " + "))
	}
	return false, provider + " 的凭据不完整，任选一组填齐：" + strings.Join(options, " 或 ")
}

const (
	maxDNSEnvEntries = 16
	// 8 KiB：Google Cloud DNS 的 GCE_SERVICE_ACCOUNT 是整份服务账号 JSON，约 2.4 KB，放不进旧的 2 KiB 上限。
	maxDNSEnvValue = 8192
)

// dnsEnvKey 与 pdnd/certs 的 dnsEnvKey 同一口径：大写字母开头，大写字母、数字、下划线，最长 64。
var dnsEnvKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// dnsEnvDenied 与 pdnd/certs 的 dnsEnvDenied 同一口径：这些变量会改变节点进程自己的行为，不是托管商的凭据。
func dnsEnvDenied(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "SHELL", "TMPDIR", "TZ", "IFS", "GODEBUG", "GOMAXPROCS", "GOGC", "GOMEMLIMIT":
		return true
	}
	for _, prefix := range []string{"LD_", "DYLD_", "SSL_", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "REQUESTS_", "CURL_", "XDG_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// takeCertChallenge 从内核形状里取走 cert_challenge / dns_provider / dns_env 并校验，返回错误字段（键是表单路径）。
// 这三个键只给节点端的证书管理用，内核校验器是严格解码、不认它们，所以先剥出来单独校验，剩下的再交给它。
//
// 规则：
//   - 只有 cert_mode=acme 才能选 dns；file 模式带 cert_challenge / dns_* 直接报错（会被悄悄忽略的配置比拒绝更糟）；
//   - dns 必须选 DNSProviders 里的托管商，凭据必须带齐该托管商的必填变量，值是非空字符串；
//   - 凭据变量名合规（见 dnsEnvKey / dnsEnvDenied），最多 16 项，每个值最长 8192 字节；
//   - 选 http（或不选）时不许带 dns_provider / dns_env。
//
// 返回的第二个值是 cert_challenge 是否是 dns，调用方用它再查证书名字不能是 IP。
func takeCertChallenge(nodeType string, kernelShape map[string]any) (fields map[string]string, isDNS bool) {
	fields = map[string]string{}
	challengeRaw, hasChallenge := kernelShape["cert_challenge"]
	providerRaw, hasProvider := kernelShape["dns_provider"]
	envRaw, hasEnv := kernelShape["dns_env"]
	delete(kernelShape, "cert_challenge")
	delete(kernelShape, "dns_provider")
	delete(kernelShape, "dns_env")
	if !hasChallenge && !hasProvider && !hasEnv {
		return fields, false
	}
	if !UsesCertificate(nodeType, kernelShape) && !certModeAllowsChallenge(nodeType) {
		fields["protocol_config.cert_challenge"] = "这个协议没有服务端证书，不能设证书验证方式"
		return fields, false
	}
	mode, _ := kernelShape["cert_mode"].(string)
	if !strings.EqualFold(strings.TrimSpace(mode), CertModeACME) {
		fields["protocol_config.cert_challenge"] = "只有自动申请证书才能选验证方式；手填证书路径时不要带验证方式和 DNS 凭据"
		return fields, false
	}

	challenge := CertChallengeHTTP
	if hasChallenge {
		text, ok := challengeRaw.(string)
		if !ok {
			fields["protocol_config.cert_challenge"] = "验证方式必须是字符串"
			return fields, false
		}
		challenge = strings.ToLower(strings.TrimSpace(text))
		if challenge == "" {
			challenge = CertChallengeHTTP
		}
	}
	switch challenge {
	case CertChallengeHTTP:
		if hasProvider || hasEnv {
			fields["protocol_config.dns_provider"] = "验证方式是 HTTP-01 时不要填 DNS 托管商和凭据"
		}
		return fields, false
	case CertChallengeDNS:
	default:
		fields["protocol_config.cert_challenge"] = "验证方式只能是 http（HTTP-01）或 dns（DNS-01）"
		return fields, false
	}

	provider, _ := providerRaw.(string)
	provider = strings.ToLower(strings.TrimSpace(provider))
	schemes, known := DNSProviders[provider]
	if !hasProvider || provider == "" {
		fields["protocol_config.dns_provider"] = "DNS-01 必须选择 DNS 托管商"
	} else if !known {
		fields["protocol_config.dns_provider"] = "不支持的 DNS 托管商：" + provider
	}

	env, envOK := envRaw.(map[string]any)
	if !hasEnv || !envOK {
		fields["protocol_config.dns_env"] = "DNS-01 必须填托管商的 API 凭据（变量名到值的对象）"
		return fields, true
	}
	if len(env) > maxDNSEnvEntries {
		fields["protocol_config.dns_env"] = "凭据变量最多 16 项"
		return fields, true
	}
	for key, value := range env {
		text, isString := value.(string)
		switch {
		case !dnsEnvKey.MatchString(key) || dnsEnvDenied(key):
			fields["protocol_config.dns_env"] = "凭据变量名不合规：" + key + "（只能是大写字母、数字、下划线，且不能是 PATH、LD_ 开头等进程级变量）"
		case !isString:
			fields["protocol_config.dns_env"] = "凭据变量 " + key + " 的值必须是字符串"
		case len(text) > maxDNSEnvValue:
			fields["protocol_config.dns_env"] = "凭据变量 " + key + " 的值太长"
		}
		if _, bad := fields["protocol_config.dns_env"]; bad {
			return fields, true
		}
	}
	if known {
		if ok, problem := dnsCredentialsComplete(provider, schemes, env); !ok {
			fields["protocol_config.dns_env"] = problem
		}
	}
	return fields, true
}

// certModeAllowsChallenge 报告这个协议是否可能用到证书（不看 tls 开关）：socks、http、trojan、vless、vmess 的 UsesCertificate 取决于 tls，
// 但管理员先填验证方式、后开 TLS 的顺序是合理的，校验不该因此拒绝。
func certModeAllowsChallenge(nodeType string) bool {
	switch nodeType {
	case "hysteria2", "hy3", "fraw", "tuic", "juicity", "naive", "anytls", "socks", "http", "trojan", "vless", "vmess":
		return true
	}
	return false
}

// CertDNSProblem 在协议配置通过校验之后、按证书名字再查一遍 DNS-01 的限制：只能给域名申请，不能给 IP。
// 返回中文错误，合格返回 ""。
func CertDNSProblem(id string) string {
	if net.ParseIP(NormalizeCertIdentifier(id)) != nil {
		return "DNS-01 只能给域名申请证书，不能给 IP 地址；IP 请改用 HTTP-01（需要 80 端口）"
	}
	return ""
}
