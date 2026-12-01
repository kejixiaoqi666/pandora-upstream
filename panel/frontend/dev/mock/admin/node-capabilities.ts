// 由 panel/internal/module/node/service/capabilities_mock_test.go 从 nodeCapabilities 导出，不要手改。
// prettier-ignore
export const NODE_CAPABILITIES = [
  [
    "defense_v1",
    "防御层",
    "节点端版本不支持：防御开关与规则包不会下发到这台机器，防御中心对它不生效"
  ],
  [
    "upgrade_v1",
    "在线升级",
    "节点端版本过旧，或机器上没装 root 侧升级助手：后台不能在线升级这台，要用安装命令手动升级"
  ],
  [
    "hy2_hop",
    "端口跳跃（hysteria2）",
    "节点端版本不支持：这台服务器的 hysteria2 节点不能设跳跃端口（要求服务器上所有在线机器都支持）"
  ],
  [
    "proto_hy3_v1",
    "HY3 协议",
    "节点端版本不支持：这台服务器不能上线 HY3 节点（要求服务器上所有在线机器都支持）"
  ],
  [
    "proto_fless_v1",
    "Fless 协议",
    "节点端版本不支持：这台服务器不能上线 Fless 节点（要求服务器上所有在线机器都支持）"
  ],
  [
    "proto_fraw_v1",
    "Fraw 协议",
    "节点端版本不支持：这台服务器不能上线 Fraw 节点（要求服务器上所有在线机器都支持）"
  ],
  [
    "fraw_media_v1",
    "Fraw 媒体模式",
    "节点端版本不支持：这台服务器的 Fraw 节点只能用 DataChannel 模式（要求服务器上所有在线机器都支持）"
  ],
  [
    "ss_uot_v1",
    "Shadowsocks UDP over TCP",
    "节点端版本不支持：这台服务器上 Shadowsocks 节点的「UDP over TCP（客户端）」不进订阅，客户端照常走原生 UDP（要求服务器上所有在线机器都支持）"
  ],
  [
    "bandwidth_limit_v1",
    "节点总带宽上限",
    "节点端版本不支持：这台服务器上节点的「节点总带宽上限」不生效，节点照常下发、不限速（要求服务器上所有在线机器都支持才生效）"
  ],
  [
    "rule_sets_v1",
    "国家/地区与域名分类分流",
    "节点端版本不支持：这台服务器上用了「国家/地区」「域名分类」分流条件的节点不下发（要求服务器上所有在线机器都支持）"
  ],
  [
    "users_delta",
    "名单增量",
    "节点端版本不支持：名单每次整份重发，功能正常，只是流量与内存多一些"
  ],
  [
    "access_v1",
    "访问留证",
    "节点端版本不支持：这台机器不上报访问留证，溯源里看不到经它的连接"
  ]
] as const
