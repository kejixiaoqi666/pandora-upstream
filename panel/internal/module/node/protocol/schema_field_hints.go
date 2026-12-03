package protocol

// 表单字段的大白话说明：每个常用字段（非高级）都要有一句「这是什么、不懂怎么办」。
// 通用说明按字段路径给全部协议，个别协议用 fieldHintOverrides 覆盖；
// withForms 只补 Hints 里还没有的键，所以 schema.go 与 protocolForms 里单独写的说明优先。
// 守卫：TestEveryPrimaryFieldHasHint。

const udpFixedHint = "这个协议固定走 UDP，不用改。"

const transportNetworkHint = "数据在网络上的传输方式，不懂就保持默认。改成 ws、httpupgrade、grpc、xhttp 通常是为了套 CDN；客户端会从订阅里自动拿到同样的设置。"

// fieldHintDefaults 按字段路径给所有协议的通用说明。
var fieldHintDefaults = map[string]string{ //nolint:gosec // G101：键是表单字段路径（password 等），值是中文说明，不是凭据
	"network":                       "传输方式，一般保持默认，不用改。",
	"tls":                           "打开后节点用证书做 TLS 加密，下面要配证书（可以自动申请）。不懂就保持默认。",
	"security":                      "加密层，不懂就保持默认。",
	"reality_settings.private_key":  "REALITY 私钥：只保存在面板和节点上，读接口不再回显，不要外传。点「生成密钥对」会自动生成；编辑时留空表示不改。",
	"reality_settings.public_key":   "与私钥配对的公钥，会写进用户订阅。点「生成密钥对」时与私钥一起更新，不要手改。",
	"network_settings.path":         "WebSocket、HTTP 升级、XHTTP 的请求路径，例如 /ws。套 CDN 或反代时要和那边配的路径一致，客户端从订阅里自动拿到。",
	"network_settings.headers.Host": "请求头里的域名。套 CDN 时填 CDN 上绑定的域名，客户端会带上这个 Host。",
	"network_settings.serviceName":  "gRPC 服务名，节点和客户端必须相同；套 CDN 时与 CDN 上的 gRPC 路径一致。",
	"network_settings.mode":         "XHTTP 的上下行传输方式，不懂就选 auto。",
	"mask_password":                 "mKCP 掩码选 mkcp-aes128gcm 时用的密码，客户端要填同一个。",
	"congestion_control":            "拥塞控制算法，不懂就保持默认；bbr 在高延迟线路上通常更快。",
	"zero_rtt":                      "0-RTT：省一次握手往返、连接更快，但有被重放的理论风险；不懂就保持默认。",
	"obfs.type":                     "salamander 会把 UDP 包混淆成随机字节，抗识别；选了要填混淆密码。obfs2 是 HY3 的加密混淆，校验不过的包一律不回、防重放，但只有我们的专属客户端能连，订阅里不会给第三方客户端下发这个节点。留空表示不混淆。",
	"obfs.password":                 "混淆密码，客户端要填同一个。",
	"bandwidth.up":                  "上行带宽上限（Mbps），留空不限；不懂就留空。",
	"bandwidth.down":                "下行带宽上限（Mbps），留空不限；不懂就留空。",
	"ignore_client_bandwidth":       "开了以后服务端不按客户端填的带宽硬发（Brutal），一律用 BBR 拥塞控制，客户端也跟着走 BBR。客户端带宽填高于线路实际时会持续丢包、吞吐忽高忽低，开这个更稳；代价是跑不满线路时提速慢一点。开了就不能再填上下行带宽；套餐与用户的限速照常生效，与此无关。",
	"hop_ports":                     "客户端在主端口和这组 UDP 端口之间轮换连接，躲开运营商对单个 UDP 端口的限速；留空只用主端口。写区间或逗号列表（如 20000-20050 或 20000,20005），最多 64 个；节点端要先升级到支持端口跳跃的版本，否则保存会被拒绝。订阅里只有 Clash Meta 与 sing-box 1.11 以上带跳跃端口，其余客户端只连主端口。",
	"hop_interval":                  "客户端换端口的间隔，5 秒到 1 小时之间的整秒（如 30s、1m）；留空按客户端默认（30 秒）。",
	"version":                       "ShadowTLS 协议版本，缺省 3，客户端也要选同一个版本。",
	"password":                      "客户端连这个节点用的密码，请用足够长的随机串。",
	"server_port":                   "被借用握手的站点端口，缺省 443。",
	"method":                        "内层 Shadowsocks 的加密方式，客户端要选一样的。",
	"strict":                        "ShadowTLS 严格模式：只接受 TLS 1.3 握手，更安全，但要求握手站点支持 TLS 1.3；不懂就保持默认。",
}

// fieldHintOverrides 个别协议对通用说明的覆盖。
var fieldHintOverrides = map[string]map[string]string{
	"vless":     {"network": transportNetworkHint},
	"vmess":     {"network": transportNetworkHint, "security": "VMess 的数据加密算法，缺省 auto 即可，客户端会自动协商。"},
	"trojan":    {"network": transportNetworkHint, "tls": "选 1 · TLS 要证书（自动申请或手填）；选 2 · REALITY 借用真实站点的握手、不要证书。不懂就保持默认。"},
	"hysteria2": {"network": udpFixedHint},
	"hy3":       {"network": udpFixedHint},
	"tuic":      {"network": udpFixedHint, "congestion_control": "拥塞控制算法，缺省 cubic；bbr 在高延迟线路上通常更快。"},
	"juicity":   {"network": udpFixedHint},
	"mieru":     {"transport": "TCP 或 UDP，缺省 TCP；客户端要选同一种。"},
}

// withFieldHints 给 fields 里还没有说明的字段补上通用或覆盖的说明，返回新的 map（不改入参）。
func withFieldHints(nodeType string, fields []FormField, hints map[string]string) map[string]string {
	out := cloneStringMap(hints)
	if out == nil {
		out = make(map[string]string)
	}
	for _, f := range fields {
		if _, ok := out[f.Path]; ok {
			continue
		}
		if text, ok := fieldHintOverrides[nodeType][f.Path]; ok {
			out[f.Path] = text
		} else if text, ok := fieldHintDefaults[f.Path]; ok {
			out[f.Path] = text
		}
	}
	return out
}
