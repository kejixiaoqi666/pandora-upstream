// prettier-ignore
export const NODE_PROTOCOL_SCHEMAS = {
  "schemas": [
    {
      "node_type": "anytls",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "tls",
        "cert_mode",
        "cert_path",
        "key_path",
        "padding_scheme",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "utls",
        "fallback",
        "security",
        "reality_settings.dest",
        "reality_settings.server_name",
        "reality_settings.private_key",
        "reality_settings.public_key",
        "reality_settings.short_id",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_idle_session_check_interval",
        "client_idle_session_timeout",
        "client_min_idle_session",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "tcp"
        ],
        "security": [
          "reality"
        ],
        "utls": [
          "chrome",
          "firefox",
          "safari",
          "ios",
          "android",
          "edge",
          "360",
          "qq",
          "random"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_idle_session_check_interval": "number",
        "client_idle_session_timeout": "number",
        "client_min_idle_session": "number",
        "dns_env": "json",
        "padding_scheme": "json",
        "reality_settings.server_name": "list",
        "reality_settings.short_id": "list",
        "tls": "boolean",
        "tls_settings.allow_insecure": "boolean"
      },
      "sensitive_properties": [
        "private_key",
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_idle_session_check_interval": "只进订阅，mihomo 客户端多久检查一次空闲会话；留空用客户端默认（30）。",
        "client_idle_session_timeout": "只进订阅，空闲超过这个时间的会话在检查时被关掉；留空用客户端默认（30）。",
        "client_min_idle_session": "只进订阅，检查时至少保留几条空闲会话以便快速复用；留空用客户端默认（0）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "fallback": "选填，host:port。回落目标是一个明文 HTTP 站点，认证失败的探测会被转过去，让节点看起来像个普通网站；可以填本机（如 127.0.0.1:80 的本机 nginx），不能填内网地址。留空时回一个中性的 404 页面。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "传输方式，一般保持默认，不用改。",
        "reality_settings.dest": "借用握手的真实公网站点，域名:端口，例如 www.apple.com:443；dest 需支持 TLS 1.3 + X25519。不能填 IP、localhost 或内网域名。要让客户端用上后量子（X25519MLKEM768），dest 也得支持它；节点会自测，结果在节点详情「协议参数」页。",
        "reality_settings.private_key": "REALITY 私钥：只保存在面板和节点上，读接口不再回显，不要外传。点「生成密钥对」会自动生成；编辑时留空表示不改。",
        "reality_settings.public_key": "与私钥配对的公钥，会写进用户订阅。点「生成密钥对」时与私钥一起更新，不要手改。",
        "reality_settings.server_name": "可填多个，用逗号分隔；每个用户的订阅按固定规则分到其中一个，分散特征。",
        "reality_settings.short_id": "必填，可填多个（逗号分隔），每个不超过 16 位十六进制；每个用户的订阅分到其中一个。",
        "security": "缺省是证书 TLS（要证书）；选 REALITY 则不要证书，客户端需 sing-box 内核（mihomo 的 AnyTLS 暂无 REALITY）。",
        "tls": "打开后节点用证书做 TLS 加密，下面要配证书（可以自动申请）。不懂就保持默认。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。",
        "utls": "客户端模仿的浏览器 TLS 指纹，订阅三种格式都会下发；留空按 chrome。"
      },
      "note": "缺省是证书 TLS，证书必填（默认自动申请）：没证书时节点会以明文起，而客户端都强制 TLS，存得进去却谁都连不上。也可选 REALITY：借用真实站点的握手、不要证书，但客户端要 sing-box 内核。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "security",
          "label": "加密层",
          "option_labels": {
            "": "证书 TLS",
            "reality": "REALITY（免证书）"
          }
        },
        {
          "path": "tls",
          "label": "开启 TLS",
          "show_if": {
            "security": [
              ""
            ]
          }
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "security": [
              ""
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "security": [
              ""
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "security": [
              ""
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "security": [
              ""
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "security": [
              ""
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "security": [
              ""
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "padding_scheme",
          "label": "填充方案",
          "advanced": true,
          "placeholder": "[\"stop=8\",\"0=30-30\"]"
        },
        {
          "path": "utls",
          "label": "uTLS 指纹",
          "option_labels": {
            "": "留空（chrome）"
          }
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "show_if": {
            "security": [
              ""
            ]
          },
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "security": [
              ""
            ]
          }
        },
        {
          "path": "reality_settings.dest",
          "label": "REALITY 目标站（dest）",
          "show_if": {
            "security": [
              "reality"
            ]
          },
          "default": "www.apple.com:443",
          "placeholder": "www.apple.com:443"
        },
        {
          "path": "reality_settings.server_name",
          "label": "REALITY SNI",
          "show_if": {
            "security": [
              "reality"
            ]
          },
          "default": "www.apple.com",
          "placeholder": "www.apple.com"
        },
        {
          "path": "reality_settings.private_key",
          "label": "REALITY 私钥",
          "show_if": {
            "security": [
              "reality"
            ]
          }
        },
        {
          "path": "reality_settings.public_key",
          "label": "REALITY 公钥",
          "show_if": {
            "security": [
              "reality"
            ]
          }
        },
        {
          "path": "reality_settings.short_id",
          "label": "REALITY short_id",
          "show_if": {
            "security": [
              "reality"
            ]
          },
          "placeholder": "0a1b2c3d"
        },
        {
          "path": "fallback",
          "label": "回落地址",
          "placeholder": "127.0.0.1:80"
        },
        {
          "path": "client_idle_session_check_interval",
          "label": "空闲会话检查间隔（秒）",
          "advanced": true,
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_idle_session_timeout",
          "label": "空闲会话超时（秒）",
          "advanced": true,
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_min_idle_session",
          "label": "最少保留空闲会话数",
          "advanced": true,
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "fless",
      "version": 1,
      "status": "experimental",
      "required": [
        "reality_settings.dest",
        "reality_settings.server_name",
        "reality_settings.private_key",
        "reality_settings.public_key",
        "reality_settings.short_id",
        "carrier"
      ],
      "allowed_properties": [
        "network",
        "reality_settings.dest",
        "reality_settings.server_name",
        "reality_settings.private_key",
        "reality_settings.public_key",
        "reality_settings.short_id",
        "carrier",
        "topology",
        "additional_listeners",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "carrier": [
          "ftps",
          "webdav",
          "direct"
        ],
        "network": [
          "tcp"
        ],
        "topology": [
          "standard",
          "asymmetric"
        ]
      },
      "property_types": {
        "additional_listeners": "json",
        "bandwidth_limit_mbps": "number",
        "reality_settings.server_name": "list",
        "reality_settings.short_id": "list"
      },
      "sensitive_properties": [
        "private_key"
      ],
      "hints": {
        "additional_listeners": "只在上下行分离时填：1 到 3 个本机独立公网 IP，例如 [{\"listen\":\"203.0.113.9\",\"carrier\":\"webdav\"}]；REALITY 参数沿用上面这组，下行用第一个。",
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "carrier": "REALITY 里面的业务外壳：ftps 模拟 FTPS 文件传输，webdav 模拟网盘，direct 不加外壳、最快。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "Fless 固定走 TCP，端口必须是 443。",
        "reality_settings.dest": "借用握手的真实公网站点，域名:端口，例如 www.apple.com:443；dest 需支持 TLS 1.3 + X25519。不能填 IP、localhost 或内网域名。要让客户端用上后量子（X25519MLKEM768），dest 也得支持它；节点会自测，结果在节点详情「协议参数」页。",
        "reality_settings.private_key": "REALITY 私钥：只保存在面板和节点上，读接口不再回显，不要外传。点「生成密钥对」会自动生成；编辑时留空表示不改。",
        "reality_settings.public_key": "与私钥配对的公钥，会写进用户订阅。点「生成密钥对」时与私钥一起更新，不要手改。",
        "reality_settings.server_name": "可填多个，用逗号分隔；每个用户的订阅按固定规则分到其中一个，分散特征。",
        "reality_settings.short_id": "必填，可填多个（逗号分隔），每个不超过 16 位十六进制；每个用户的订阅分到其中一个。",
        "topology": "standard：上下行同一个地址；asymmetric：上行连本节点主地址，下行连下面填的附加入口（本机另一个公网 IP 的 443），抓包时两条连接对不上号。"
      },
      "note": "Fless 走 TCP 443 + REALITY，借用大厂站点握手、不用域名和证书；只下发给声明支持它的专属客户端。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "reality_settings.dest",
          "label": "REALITY 目标站（dest）",
          "default": "www.apple.com:443",
          "placeholder": "www.apple.com:443"
        },
        {
          "path": "reality_settings.server_name",
          "label": "REALITY SNI",
          "default": "www.apple.com",
          "placeholder": "www.apple.com"
        },
        {
          "path": "reality_settings.private_key",
          "label": "REALITY 私钥"
        },
        {
          "path": "reality_settings.public_key",
          "label": "REALITY 公钥"
        },
        {
          "path": "reality_settings.short_id",
          "label": "REALITY short_id",
          "placeholder": "0a1b2c3d"
        },
        {
          "path": "carrier",
          "label": "业务外壳",
          "default": "webdav",
          "option_labels": {
            "direct": "direct · 不加外壳",
            "ftps": "ftps · FTPS 文件传输",
            "webdav": "webdav · 网盘"
          }
        },
        {
          "path": "topology",
          "label": "上下行",
          "default": "standard",
          "option_labels": {
            "asymmetric": "上下行分离（附加入口）",
            "standard": "同一地址"
          }
        },
        {
          "path": "additional_listeners",
          "label": "附加入口",
          "show_if": {
            "topology": [
              "asymmetric"
            ]
          },
          "placeholder": "[{\"listen\":\"203.0.113.9\",\"carrier\":\"webdav\"}]"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "fraw",
      "version": 1,
      "status": "experimental",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path",
        "candidate_ips"
      ],
      "allowed_properties": [
        "network",
        "mode",
        "cert_mode",
        "cert_path",
        "key_path",
        "candidate_ips",
        "tls_settings.server_name",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "mode": [
          "datachannel",
          "media"
        ],
        "network": [
          "tcp"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "candidate_ips": "list",
        "dns_env": "json"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "candidate_ips": "这台机器网卡上的公网 IP（可填多个，逗号分隔），客户端只连这些地址；不能填通配、回环、组播或链路本地地址。机器在 1:1 NAT 后面（网卡上没有公网 IP）暂不支持。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "mode": "datachannel：用 WebRTC 数据通道代理 TCP/UDP；media：同样代理 TCP/UDP，但外面看是一路 VP8 视频通话（SRTP 加密的视频包），不是可播放的视频。media 要求服务器上所有在线机器的节点端都支持，客户端也要支持才连得上。",
        "network": "端口是 HTTPS 信令（TCP）；数据走 WebRTC，UDP 端口由系统分配，不占这个端口。"
      },
      "note": "Fraw 用 WebRTC 代理流量（数据通道或视频通话外形），信令走 HTTPS；只下发给声明支持它的专属客户端。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "mode",
          "label": "工作模式",
          "default": "datachannel",
          "option_labels": {
            "datachannel": "DataChannel · TCP/UDP 代理",
            "media": "media · 视频通话外形"
          }
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "candidate_ips",
          "label": "公网候选 IP",
          "placeholder": "203.0.113.10"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "advanced": true,
          "placeholder": "example.com"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "http",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode"
      ],
      "allowed_properties": [
        "network",
        "tls",
        "cert_mode",
        "cert_path",
        "key_path",
        "security",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "tcp"
        ],
        "security": [
          "none"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "dns_env": "json",
        "tls": "boolean"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "传输方式，一般保持默认，不用改。",
        "security": "加密层，不懂就保持默认。",
        "tls": "打开后节点用证书做 TLS 加密，下面要配证书（可以自动申请）。不懂就保持默认。"
      },
      "note": "开 TLS 时需要证书：默认自动申请，也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "tls",
          "label": "开启 TLS",
          "default": false
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "tls": [
              "true"
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "security",
          "label": "security",
          "advanced": true,
          "default": "none"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "hy3",
      "version": 1,
      "status": "experimental",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "cert_mode",
        "cert_path",
        "key_path",
        "obfs.type",
        "obfs.password",
        "ignore_client_bandwidth",
        "bandwidth.up",
        "bandwidth.down",
        "udp_timeout",
        "hop_ports",
        "hop_interval",
        "bandwidth_cap_mbps",
        "adaptive_brutal",
        "hy3_caps",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "hy3_mode",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "hy3_mode": [
          "turbo",
          "masque",
          "auto"
        ],
        "network": [
          "udp"
        ],
        "obfs.type": [
          "salamander",
          "obfs2"
        ]
      },
      "property_types": {
        "adaptive_brutal": "boolean",
        "bandwidth.down": "number",
        "bandwidth.up": "number",
        "bandwidth_cap_mbps": "number",
        "bandwidth_limit_mbps": "number",
        "dns_env": "json",
        "ignore_client_bandwidth": "boolean",
        "tls_settings.allow_insecure": "boolean"
      },
      "sensitive_properties": [
        "obfs.password",
        "dns_env"
      ],
      "hints": {
        "adaptive_brutal": "按实测延迟自动调 Brutal 速率：队列堆积（延迟远高于基准）时降速、稳定后逐步加回。客户端把带宽填高于线路实际时更稳；与强制 BBR 互斥。",
        "bandwidth.down": "下行带宽上限（Mbps），留空不限；不懂就留空。",
        "bandwidth.up": "上行带宽上限（Mbps），留空不限；不懂就留空。",
        "bandwidth_cap_mbps": "每个用户的带宽总上限（Mbps）：客户端填得再高也按这个值发，同一用户开多条连接时按连接数平分，防止虚报挤占节点。留空按节点上行带宽。",
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "hop_interval": "客户端换端口的间隔，5 秒到 1 小时之间的整秒（如 30s、1m）；留空按客户端默认（30 秒）。",
        "hop_ports": "客户端在主端口和这组 UDP 端口之间轮换连接，躲开运营商对单个 UDP 端口的限速；留空只用主端口。写区间或逗号列表（如 20000-20050 或 20000,20005），最多 64 个；节点端要先升级到支持端口跳跃的版本，否则保存会被拒绝。订阅里只有 Clash Meta 与 sing-box 1.11 以上带跳跃端口，其余客户端只连主端口。",
        "hy3_caps": "HY3 能力（逗号分隔，只对我们的专属客户端生效，第三方客户端照常按 HY2 连）：fec 给 UDP 加纠错、丢包时当场恢复；mp 多条线路合成一个会话，切网络不断；portpool 给每个用户下发自己的一组跳跃端口（要先填端口跳跃范围）；tcp-fallback 同端口再听 TCP，UDP 被封时走 TCP；adaptive-cc 自适应 Brutal。obfs2 在「混淆类型」里选。留空保持纯 HY2。",
        "hy3_mode": "turbo：HY3 能力协商（缺省，我们的客户端用这个）；masque：只接标准 RFC 9298 CONNECT-UDP，可过 CDN 与企业 HTTP/3 网关，我们的客户端暂不支持，订阅不出；auto：两种都接。masque 与 auto 不能配混淆。",
        "ignore_client_bandwidth": "开了以后服务端不按客户端填的带宽硬发（Brutal），一律用 BBR 拥塞控制，客户端也跟着走 BBR。客户端带宽填高于线路实际时会持续丢包、吞吐忽高忽低，开这个更稳；代价是跑不满线路时提速慢一点。开了就不能再填上下行带宽；套餐与用户的限速照常生效，与此无关。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "这个协议固定走 UDP，不用改。",
        "obfs.password": "混淆密码，客户端要填同一个。",
        "obfs.type": "salamander 会把 UDP 包混淆成随机字节，抗识别；选了要填混淆密码。obfs2 是 HY3 的加密混淆，校验不过的包一律不回、防重放，但只有我们的专属客户端能连，订阅里不会给第三方客户端下发这个节点。留空表示不混淆。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。"
      },
      "note": "HY3 是我们自己的 QUIC 协议（hysteria2 的超集），只下发给声明支持它的专属客户端；服务器上所有在线机器的节点端都要支持才能上线。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "udp"
        },
        {
          "path": "hy3_mode",
          "label": "工作模式",
          "default": "turbo",
          "option_labels": {
            "auto": "auto · 两种都接",
            "masque": "masque · 标准 CONNECT-UDP",
            "turbo": "turbo · 能力协商"
          }
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "obfs.type",
          "label": "混淆类型",
          "option_labels": {
            "": "不混淆",
            "obfs2": "obfs2（HY3，仅专属客户端）"
          }
        },
        {
          "path": "obfs.password",
          "label": "混淆密码",
          "show_if": {
            "obfs.type": [
              "salamander",
              "obfs2"
            ]
          }
        },
        {
          "path": "ignore_client_bandwidth",
          "label": "强制 BBR（忽略客户端带宽）",
          "default": false
        },
        {
          "path": "bandwidth.up",
          "label": "上行带宽（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空不限"
        },
        {
          "path": "bandwidth.down",
          "label": "下行带宽（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空不限"
        },
        {
          "path": "hop_ports",
          "label": "端口跳跃范围",
          "advanced": true,
          "placeholder": "例如 20000-20050；最多 64 个，留空不跳跃"
        },
        {
          "path": "hop_interval",
          "label": "跳跃时间间隔",
          "advanced": true,
          "placeholder": "例如 30s；留空按默认 30s"
        },
        {
          "path": "bandwidth_cap_mbps",
          "label": "客户端带宽上限（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空按节点带宽"
        },
        {
          "path": "adaptive_brutal",
          "label": "自适应 Brutal（按丢包调速率）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "default": false
        },
        {
          "path": "hy3_caps",
          "label": "HY3 能力协商",
          "advanced": true,
          "placeholder": "留空不协商；如 adaptive-cc,portpool"
        },
        {
          "path": "udp_timeout",
          "label": "UDP 超时",
          "advanced": true,
          "placeholder": "留空按 5m"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "hysteria2",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "cert_mode",
        "cert_path",
        "key_path",
        "obfs.type",
        "obfs.password",
        "ignore_client_bandwidth",
        "bandwidth.up",
        "bandwidth.down",
        "udp_timeout",
        "hop_ports",
        "hop_interval",
        "bandwidth_cap_mbps",
        "adaptive_brutal",
        "hy3_caps",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_bbr_profile",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "client_bbr_profile": [
          "standard",
          "conservative",
          "aggressive"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "udp"
        ],
        "obfs.type": [
          "salamander",
          "obfs2"
        ]
      },
      "property_types": {
        "adaptive_brutal": "boolean",
        "bandwidth.down": "number",
        "bandwidth.up": "number",
        "bandwidth_cap_mbps": "number",
        "bandwidth_limit_mbps": "number",
        "dns_env": "json",
        "ignore_client_bandwidth": "boolean",
        "tls_settings.allow_insecure": "boolean"
      },
      "sensitive_properties": [
        "obfs.password",
        "dns_env"
      ],
      "hints": {
        "adaptive_brutal": "按实测延迟自动调 Brutal 速率：队列堆积（延迟远高于基准）时降速、稳定后逐步加回。客户端把带宽填高于线路实际时更稳；与强制 BBR 互斥。",
        "bandwidth.down": "下行带宽上限（Mbps），留空不限；不懂就留空。",
        "bandwidth.up": "上行带宽上限（Mbps），留空不限；不懂就留空。",
        "bandwidth_cap_mbps": "每个用户的带宽总上限（Mbps）：客户端填得再高也按这个值发，同一用户开多条连接时按连接数平分，防止虚报挤占节点。留空按节点上行带宽。",
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_bbr_profile": "只进订阅，给 mihomo 客户端选 BBR 拥塞控制的激进程度；不填用客户端默认。仅在不设带宽（走 BBR）时有意义。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "hop_interval": "客户端换端口的间隔，5 秒到 1 小时之间的整秒（如 30s、1m）；留空按客户端默认（30 秒）。",
        "hop_ports": "客户端在主端口和这组 UDP 端口之间轮换连接，躲开运营商对单个 UDP 端口的限速；留空只用主端口。写区间或逗号列表（如 20000-20050 或 20000,20005），最多 64 个；节点端要先升级到支持端口跳跃的版本，否则保存会被拒绝。订阅里只有 Clash Meta 与 sing-box 1.11 以上带跳跃端口，其余客户端只连主端口。",
        "hy3_caps": "HY3 能力（逗号分隔，只对我们的专属客户端生效，第三方客户端照常按 HY2 连）：fec 给 UDP 加纠错、丢包时当场恢复；mp 多条线路合成一个会话，切网络不断；portpool 给每个用户下发自己的一组跳跃端口（要先填端口跳跃范围）；tcp-fallback 同端口再听 TCP，UDP 被封时走 TCP；adaptive-cc 自适应 Brutal。obfs2 在「混淆类型」里选。留空保持纯 HY2。",
        "ignore_client_bandwidth": "开了以后服务端不按客户端填的带宽硬发（Brutal），一律用 BBR 拥塞控制，客户端也跟着走 BBR。客户端带宽填高于线路实际时会持续丢包、吞吐忽高忽低，开这个更稳；代价是跑不满线路时提速慢一点。开了就不能再填上下行带宽；套餐与用户的限速照常生效，与此无关。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "这个协议固定走 UDP，不用改。",
        "obfs.password": "混淆密码，客户端要填同一个。",
        "obfs.type": "salamander 会把 UDP 包混淆成随机字节，抗识别；选了要填混淆密码。obfs2 是 HY3 的加密混淆，校验不过的包一律不回、防重放，但只有我们的专属客户端能连，订阅里不会给第三方客户端下发这个节点。留空表示不混淆。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。"
      },
      "note": "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "udp"
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "obfs.type",
          "label": "混淆类型",
          "option_labels": {
            "": "不混淆",
            "obfs2": "obfs2（HY3，仅专属客户端）"
          }
        },
        {
          "path": "obfs.password",
          "label": "混淆密码",
          "show_if": {
            "obfs.type": [
              "salamander",
              "obfs2"
            ]
          }
        },
        {
          "path": "ignore_client_bandwidth",
          "label": "强制 BBR（忽略客户端带宽）",
          "default": false
        },
        {
          "path": "bandwidth.up",
          "label": "上行带宽（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空不限"
        },
        {
          "path": "bandwidth.down",
          "label": "下行带宽（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空不限"
        },
        {
          "path": "hop_ports",
          "label": "端口跳跃范围",
          "advanced": true,
          "placeholder": "例如 20000-20050；最多 64 个，留空不跳跃"
        },
        {
          "path": "hop_interval",
          "label": "跳跃时间间隔",
          "advanced": true,
          "placeholder": "例如 30s；留空按默认 30s"
        },
        {
          "path": "bandwidth_cap_mbps",
          "label": "客户端带宽上限（Mbps）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "placeholder": "留空按节点带宽"
        },
        {
          "path": "adaptive_brutal",
          "label": "自适应 Brutal（按丢包调速率）",
          "show_if": {
            "ignore_client_bandwidth": [
              "",
              "false"
            ]
          },
          "default": false
        },
        {
          "path": "hy3_caps",
          "label": "HY3 能力协商",
          "advanced": true,
          "placeholder": "留空不协商；如 adaptive-cc,portpool"
        },
        {
          "path": "udp_timeout",
          "label": "UDP 超时",
          "advanced": true,
          "placeholder": "留空按 5m"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          }
        },
        {
          "path": "client_bbr_profile",
          "label": "BBR 档位（客户端）",
          "advanced": true,
          "option_labels": {
            "": "留空（standard）"
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "juicity",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "cert_mode",
        "cert_path",
        "key_path",
        "congestion_control",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "congestion_control": [
          "cubic",
          "new_reno",
          "bbr"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "udp"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "dns_env": "json"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "congestion_control": "拥塞控制算法，不懂就保持默认；bbr 在高延迟线路上通常更快。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "这个协议固定走 UDP，不用改。"
      },
      "note": "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "udp"
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "congestion_control",
          "label": "拥塞控制",
          "option_labels": {
            "": "默认"
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "mieru",
      "version": 1,
      "status": "stable",
      "required": [],
      "allowed_properties": [
        "transport",
        "client_multiplexing",
        "client_handshake_mode",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "client_handshake_mode": [
          "HANDSHAKE_STANDARD",
          "HANDSHAKE_NO_WAIT"
        ],
        "client_multiplexing": [
          "MULTIPLEXING_OFF",
          "MULTIPLEXING_LOW",
          "MULTIPLEXING_MIDDLE",
          "MULTIPLEXING_HIGH"
        ],
        "transport": [
          "TCP",
          "UDP"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number"
      },
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "client_handshake_mode": "只进订阅。NO_WAIT 是 0-RTT 握手，更快但重放风险更高；不懂就留空。",
        "client_multiplexing": "只进订阅，客户端把多少连接合并进一条底层连接；不懂就留空。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "transport": "TCP 或 UDP，缺省 TCP；客户端要选同一种。"
      },
      "note": "只有传输方式一项。",
      "fields": [
        {
          "path": "transport",
          "label": "传输方式",
          "default": "TCP"
        },
        {
          "path": "client_multiplexing",
          "label": "多路复用（客户端）",
          "advanced": true,
          "option_labels": {
            "": "留空（LOW）"
          }
        },
        {
          "path": "client_handshake_mode",
          "label": "握手模式（客户端）",
          "advanced": true,
          "option_labels": {
            "": "留空（STANDARD）"
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "naive",
      "version": 1,
      "status": "stable",
      "required": [
        "tls",
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "tls",
        "cert_mode",
        "cert_path",
        "key_path",
        "security",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "fallback",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "tcp"
        ],
        "security": [
          "none"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "dns_env": "json",
        "tls": "boolean",
        "tls_settings.allow_insecure": "boolean"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "fallback": "选填，host:port。回落目标是一个明文 HTTP 站点，认证失败的探测会被转过去，让节点看起来像个普通网站；可以填本机（如 127.0.0.1:80 的本机 nginx），不能填内网地址。留空时回一个中性的 404 页面。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "传输方式，一般保持默认，不用改。",
        "security": "加密层，不懂就保持默认。",
        "tls": "打开后节点用证书做 TLS 加密，下面要配证书（可以自动申请）。不懂就保持默认。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。"
      },
      "note": "必须开 TLS；证书默认自动申请，也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "tls",
          "label": "开启 TLS",
          "default": true
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "security",
          "label": "security",
          "advanced": true,
          "default": "none"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          }
        },
        {
          "path": "fallback",
          "label": "回落地址",
          "placeholder": "127.0.0.1:80"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "shadowsocks",
      "version": 1,
      "status": "stable",
      "required": [
        "cipher"
      ],
      "allowed_properties": [
        "cipher",
        "client_mux_protocol",
        "client_mux_max_connections",
        "client_mux_padding",
        "client_udp_over_tcp",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "methods": [
        "aes-128-gcm",
        "aes-256-gcm",
        "chacha20-ietf-poly1305",
        "2022-blake3-aes-128-gcm",
        "2022-blake3-aes-256-gcm"
      ],
      "enums": {
        "client_mux_protocol": [
          "h2mux",
          "smux",
          "yamux"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_mux_max_connections": "number",
        "client_mux_padding": "boolean",
        "client_udp_over_tcp": "boolean"
      },
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cipher": "2022 开头的是 Shadowsocks 2022：服务端密钥由面板按节点生成，用户密钥跟随各自的订阅链接，不用填密码；Clash Premium、Surfboard、Loon、Stash 不支持，这几种订阅里会略过该节点。",
        "client_mux_max_connections": "客户端最多建几条物理 TCP，流平摊在上面；h2mux 实测 12–16 最好。留空用客户端默认。",
        "client_mux_padding": "开了客户端给开头几帧加随机填充，让流量特征不那么好认，多一点流量；不开也能连。",
        "client_mux_protocol": "只进订阅：Clash Meta、sing-box 客户端把多条连接合进少数几条 TCP，省掉每次握手。节点端自动识别，不用改节点。VLESS 开了流控（Vision）时不能开。",
        "client_udp_over_tcp": "只进订阅：Clash Meta、sing-box 客户端把 UDP 包在 TCP 里发，适合运营商限 UDP 的网络；代价是游戏、语音延迟略高。不能和多路复用同开。节点端版本不支持时自动不下发。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。"
      },
      "note": "只有加密方式一项；用户密钥由面板按订阅生成。",
      "fields": [
        {
          "path": "cipher",
          "label": "加密方式",
          "default": "aes-256-gcm"
        },
        {
          "path": "client_mux_protocol",
          "label": "多路复用（客户端）",
          "advanced": true,
          "option_labels": {
            "": "关闭",
            "h2mux": "h2mux（推荐）"
          }
        },
        {
          "path": "client_mux_max_connections",
          "label": "最大连接数",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          },
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_mux_padding",
          "label": "填充",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          }
        },
        {
          "path": "client_udp_over_tcp",
          "label": "UDP over TCP（客户端）",
          "advanced": true
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "shadowtls",
      "version": 1,
      "status": "stable",
      "required": [
        "password"
      ],
      "allowed_properties": [
        "network",
        "version",
        "password",
        "server",
        "handshake_server",
        "server_port",
        "method",
        "strict",
        "wildcard_sni",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "method": [
          "aes-128-gcm",
          "aes-256-gcm",
          "chacha20-ietf-poly1305"
        ],
        "network": [
          "tcp"
        ],
        "wildcard_sni": [
          "off",
          "authed",
          "all"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "server_port": "number",
        "strict": "boolean",
        "version": "number"
      },
      "sensitive_properties": [
        "password"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "handshake_server": "被借用握手的真实站点。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "method": "内层 Shadowsocks 的加密方式，客户端要选一样的。",
        "network": "传输方式，一般保持默认，不用改。",
        "password": "客户端连这个节点用的密码，请用足够长的随机串。",
        "server_port": "被借用握手的站点端口，缺省 443。",
        "strict": "ShadowTLS 严格模式：只接受 TLS 1.3 握手，更安全，但要求握手站点支持 TLS 1.3；不懂就保持默认。",
        "version": "ShadowTLS 协议版本，缺省 3，客户端也要选同一个版本。",
        "wildcard_sni": "打开后服务端用客户端给的 SNI 当握手目标，等于认证用户能让节点去连任意主机的 443；默认 off。"
      },
      "note": "借用一个真实站点的 TLS 握手，外面再套一层 Shadowsocks。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "version",
          "label": "版本",
          "default": 3
        },
        {
          "path": "password",
          "label": "密码"
        },
        {
          "path": "handshake_server",
          "label": "握手站点",
          "placeholder": "www.apple.com"
        },
        {
          "path": "server_port",
          "label": "握手端口",
          "placeholder": "443"
        },
        {
          "path": "server",
          "label": "内层服务地址",
          "advanced": true
        },
        {
          "path": "method",
          "label": "内层加密方式",
          "default": "aes-256-gcm"
        },
        {
          "path": "strict",
          "label": "严格模式",
          "default": false
        },
        {
          "path": "wildcard_sni",
          "label": "通配 SNI",
          "default": "off"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "socks",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode"
      ],
      "allowed_properties": [
        "network",
        "tls",
        "cert_mode",
        "cert_path",
        "key_path",
        "security",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "tcp",
          "udp"
        ],
        "security": [
          "none"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "dns_env": "json",
        "tls": "boolean"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "传输方式，一般保持默认，不用改。",
        "security": "加密层，不懂就保持默认。",
        "tls": "打开后节点用证书做 TLS 加密，下面要配证书（可以自动申请）。不懂就保持默认。"
      },
      "note": "开 TLS 时需要证书：默认自动申请，也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式"
        },
        {
          "path": "tls",
          "label": "开启 TLS",
          "default": false
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "tls": [
              "true"
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "true"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "security",
          "label": "security",
          "advanced": true,
          "default": "none"
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "trojan",
      "version": 1,
      "status": "stable",
      "required": [
        "tls",
        "cert_mode"
      ],
      "allowed_properties": [
        "network",
        "tls",
        "utls",
        "network_settings.path",
        "network_settings.headers.Host",
        "network_settings.serviceName",
        "network_settings.mode",
        "ws_path",
        "grpc_path",
        "cert_mode",
        "cert_path",
        "key_path",
        "reality_settings.dest",
        "reality_settings.server_name",
        "reality_settings.private_key",
        "reality_settings.public_key",
        "reality_settings.short_id",
        "fallback",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "mtu",
        "tti",
        "uplink_capacity",
        "downlink_capacity",
        "congestion",
        "read_buffer_size",
        "write_buffer_size",
        "mask",
        "mask_password",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_mux_protocol",
        "client_mux_max_connections",
        "client_mux_padding",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "client_mux_protocol": [
          "h2mux",
          "smux",
          "yamux"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "tcp",
          "ws",
          "httpupgrade",
          "grpc",
          "h2",
          "mkcp"
        ],
        "tls": [
          "1",
          "2"
        ],
        "utls": [
          "chrome",
          "firefox",
          "safari",
          "ios",
          "android",
          "edge",
          "360",
          "qq",
          "random"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_mux_max_connections": "number",
        "client_mux_padding": "boolean",
        "congestion": "boolean",
        "dns_env": "json",
        "downlink_capacity": "number",
        "mtu": "number",
        "read_buffer_size": "number",
        "reality_settings.server_name": "list",
        "reality_settings.short_id": "list",
        "tls": "number",
        "tls_settings.allow_insecure": "boolean",
        "tti": "number",
        "uplink_capacity": "number",
        "write_buffer_size": "number"
      },
      "sensitive_properties": [
        "private_key",
        "mask_password",
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_mux_max_connections": "客户端最多建几条物理 TCP，流平摊在上面；h2mux 实测 12–16 最好。留空用客户端默认。",
        "client_mux_padding": "开了客户端给开头几帧加随机填充，让流量特征不那么好认，多一点流量；不开也能连。",
        "client_mux_protocol": "只进订阅：Clash Meta、sing-box 客户端把多条连接合进少数几条 TCP，省掉每次握手。节点端自动识别，不用改节点。VLESS 开了流控（Vision）时不能开。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "fallback": "选填，host:port。回落目标是一个明文 HTTP 站点，认证失败的探测会被转过去，让节点看起来像个普通网站；可以填本机（如 127.0.0.1:80 的本机 nginx），不能填内网地址。留空时回一个中性的 404 页面。只在 tcp 传输上生效。",
        "grpc_path": "旧字段名，与 serviceName 二选一即可。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "mask": "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
        "mask_password": "mKCP 掩码选 mkcp-aes128gcm 时用的密码，客户端要填同一个。",
        "network": "数据在网络上的传输方式，不懂就保持默认。改成 ws、httpupgrade、grpc、xhttp 通常是为了套 CDN；客户端会从订阅里自动拿到同样的设置。",
        "network_settings.headers.Host": "请求头里的域名。套 CDN 时填 CDN 上绑定的域名，客户端会带上这个 Host。",
        "network_settings.mode": "XHTTP 的上下行传输方式，不懂就选 auto。",
        "network_settings.path": "WebSocket、HTTP 升级、XHTTP 的请求路径，例如 /ws。套 CDN 或反代时要和那边配的路径一致，客户端从订阅里自动拿到。",
        "network_settings.serviceName": "gRPC 服务名，节点和客户端必须相同；套 CDN 时与 CDN 上的 gRPC 路径一致。",
        "reality_settings.dest": "借用握手的真实公网站点，域名:端口，例如 www.apple.com:443；dest 需支持 TLS 1.3 + X25519。不能填 IP、localhost 或内网域名。要让客户端用上后量子（X25519MLKEM768），dest 也得支持它；节点会自测，结果在节点详情「协议参数」页。",
        "reality_settings.private_key": "REALITY 私钥：只保存在面板和节点上，读接口不再回显，不要外传。点「生成密钥对」会自动生成；编辑时留空表示不改。",
        "reality_settings.public_key": "与私钥配对的公钥，会写进用户订阅。点「生成密钥对」时与私钥一起更新，不要手改。",
        "reality_settings.server_name": "可填多个，用逗号分隔；每个用户的订阅按固定规则分到其中一个，分散特征。",
        "reality_settings.short_id": "必填，可填多个（逗号分隔），每个不超过 16 位十六进制；每个用户的订阅分到其中一个。",
        "tls": "选 1 · TLS 要证书（自动申请或手填）；选 2 · REALITY 借用真实站点的握手、不要证书。不懂就保持默认。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。",
        "utls": "客户端模仿的浏览器 TLS 指纹，订阅三种格式都会下发；留空按 chrome。",
        "ws_path": "旧字段名，与「路径」二选一即可。"
      },
      "note": "缺省是普通 TLS（1）+ 自动申请证书（Let's Encrypt）：上线前把对外地址解析到这台服务器；也可选 REALITY（2）。Trojan 不能不加密；没有流控。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "tls",
          "label": "加密",
          "default": 1,
          "option_labels": {
            "1": "1 · TLS",
            "2": "2 · REALITY"
          }
        },
        {
          "path": "utls",
          "label": "uTLS 指纹",
          "option_labels": {
            "": "留空（chrome）"
          }
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          }
        },
        {
          "path": "reality_settings.dest",
          "label": "REALITY 目标站（dest）",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "default": "www.apple.com:443",
          "placeholder": "www.apple.com:443"
        },
        {
          "path": "reality_settings.server_name",
          "label": "REALITY SNI",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "default": "www.apple.com",
          "placeholder": "www.apple.com"
        },
        {
          "path": "reality_settings.private_key",
          "label": "REALITY 私钥",
          "show_if": {
            "tls": [
              "2"
            ]
          }
        },
        {
          "path": "reality_settings.public_key",
          "label": "REALITY 公钥",
          "show_if": {
            "tls": [
              "2"
            ]
          }
        },
        {
          "path": "reality_settings.short_id",
          "label": "REALITY short_id",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "placeholder": "0a1b2c3d"
        },
        {
          "path": "network_settings.path",
          "label": "路径（path）",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2"
            ]
          },
          "placeholder": "/ws"
        },
        {
          "path": "network_settings.headers.Host",
          "label": "Host 头",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2",
              "grpc"
            ]
          },
          "placeholder": "cdn.example.com"
        },
        {
          "path": "network_settings.serviceName",
          "label": "gRPC serviceName",
          "show_if": {
            "network": [
              "grpc"
            ]
          },
          "placeholder": "grpc"
        },
        {
          "path": "network_settings.mode",
          "label": "XHTTP 模式",
          "show_if": {
            "network": []
          }
        },
        {
          "path": "ws_path",
          "label": "ws_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "ws"
            ]
          }
        },
        {
          "path": "grpc_path",
          "label": "grpc_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "grpc"
            ]
          }
        },
        {
          "path": "fallback",
          "label": "回落地址",
          "show_if": {
            "network": [
              "tcp",
              ""
            ]
          },
          "placeholder": "127.0.0.1:80"
        },
        {
          "path": "mask",
          "label": "mKCP 掩码",
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "none 或 mkcp-aes128gcm"
        },
        {
          "path": "mask_password",
          "label": "掩码密码",
          "show_if": {
            "mask": [
              "mkcp-aes128gcm"
            ],
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "mtu",
          "label": "MTU",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "tti",
          "label": "TTI（毫秒）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "uplink_capacity",
          "label": "上行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 5"
        },
        {
          "path": "downlink_capacity",
          "label": "下行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 20"
        },
        {
          "path": "congestion",
          "label": "拥塞控制",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "read_buffer_size",
          "label": "读缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "write_buffer_size",
          "label": "写缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "client_mux_protocol",
          "label": "多路复用（客户端）",
          "advanced": true,
          "option_labels": {
            "": "关闭",
            "h2mux": "h2mux（推荐）"
          }
        },
        {
          "path": "client_mux_max_connections",
          "label": "最大连接数",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          },
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_mux_padding",
          "label": "填充",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "tuic",
      "version": 1,
      "status": "stable",
      "required": [
        "cert_mode",
        "cert_path",
        "key_path"
      ],
      "allowed_properties": [
        "network",
        "cert_mode",
        "cert_path",
        "key_path",
        "congestion_control",
        "auth_timeout",
        "heartbeat",
        "udp_timeout",
        "zero_rtt",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_udp_relay_mode",
        "client_reduce_rtt",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "client_udp_relay_mode": [
          "native",
          "quic"
        ],
        "congestion_control": [
          "cubic",
          "new_reno",
          "bbr"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "network": [
          "udp"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_reduce_rtt": "boolean",
        "dns_env": "json",
        "tls_settings.allow_insecure": "boolean",
        "zero_rtt": "boolean"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_reduce_rtt": "只进订阅，让客户端用 0-RTT 更快建连，代价是重放风险稍高；需要服务端也开 0-RTT。",
        "client_udp_relay_mode": "只进订阅。native 延迟低、quic 能穿过会丢 UDP 的网络；不懂就留空。",
        "congestion_control": "拥塞控制算法，缺省 cubic；bbr 在高延迟线路上通常更快。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "network": "这个协议固定走 UDP，不用改。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。",
        "zero_rtt": "0-RTT：省一次握手往返、连接更快，但有被重放的理论风险；不懂就保持默认。"
      },
      "note": "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "udp"
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "congestion_control",
          "label": "拥塞控制",
          "option_labels": {
            "": "留空（cubic）"
          }
        },
        {
          "path": "zero_rtt",
          "label": "0-RTT"
        },
        {
          "path": "auth_timeout",
          "label": "认证超时",
          "advanced": true,
          "placeholder": "留空按 3s"
        },
        {
          "path": "heartbeat",
          "label": "心跳间隔",
          "advanced": true,
          "placeholder": "留空按 10s"
        },
        {
          "path": "udp_timeout",
          "label": "UDP 超时",
          "advanced": true,
          "placeholder": "留空按 5m"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ]
          }
        },
        {
          "path": "client_udp_relay_mode",
          "label": "UDP 转发模式（客户端）",
          "advanced": true,
          "option_labels": {
            "": "留空（客户端默认）"
          }
        },
        {
          "path": "client_reduce_rtt",
          "label": "0-RTT（客户端）",
          "advanced": true
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "vless",
      "version": 1,
      "status": "stable",
      "required": [],
      "allowed_properties": [
        "network",
        "tls",
        "utls",
        "network_settings.path",
        "network_settings.headers.Host",
        "network_settings.serviceName",
        "network_settings.mode",
        "ws_path",
        "grpc_path",
        "headers",
        "sc_max_each_post_bytes",
        "sc_min_posts_interval_ms",
        "sc_max_buffered_posts",
        "sc_stream_up_server_secs",
        "session_placement",
        "session_key",
        "seq_placement",
        "seq_key",
        "uplink_http_method",
        "uplink_data_placement",
        "uplink_data_key",
        "uplink_chunk_size",
        "server_max_header_bytes",
        "cert_path",
        "key_path",
        "mtu",
        "tti",
        "uplink_capacity",
        "downlink_capacity",
        "congestion",
        "read_buffer_size",
        "write_buffer_size",
        "mask",
        "mask_password",
        "reality_settings.dest",
        "reality_settings.server_name",
        "reality_settings.private_key",
        "reality_settings.public_key",
        "reality_settings.short_id",
        "flow",
        "fallback",
        "cert_mode",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_mux_protocol",
        "client_mux_max_connections",
        "client_mux_padding",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "client_mux_protocol": [
          "h2mux",
          "smux",
          "yamux"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "flow": [
          "xtls-rprx-vision",
          "xtls-rprx-vision-udp443"
        ],
        "mode": [
          "auto",
          "packet-up",
          "stream-up",
          "stream-one",
          "stream-down"
        ],
        "network": [
          "tcp",
          "ws",
          "httpupgrade",
          "grpc",
          "h2",
          "xhttp",
          "xhttp-h3",
          "mkcp"
        ],
        "seq_placement": [
          "path",
          "query",
          "header",
          "cookie"
        ],
        "session_placement": [
          "path",
          "query",
          "header",
          "cookie"
        ],
        "tls": [
          "0",
          "1",
          "2"
        ],
        "uplink_data_placement": [
          "body",
          "query",
          "header",
          "cookie"
        ],
        "uplink_http_method": [
          "GET",
          "POST"
        ],
        "utls": [
          "chrome",
          "firefox",
          "safari",
          "ios",
          "android",
          "edge",
          "360",
          "qq",
          "random"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_mux_max_connections": "number",
        "client_mux_padding": "boolean",
        "congestion": "boolean",
        "dns_env": "json",
        "downlink_capacity": "number",
        "headers": "json",
        "mtu": "number",
        "read_buffer_size": "number",
        "reality_settings.server_name": "list",
        "reality_settings.short_id": "list",
        "sc_max_buffered_posts": "number",
        "sc_max_each_post_bytes": "json",
        "sc_min_posts_interval_ms": "json",
        "sc_stream_up_server_secs": "json",
        "server_max_header_bytes": "number",
        "tls": "number",
        "tls_settings.allow_insecure": "boolean",
        "tti": "number",
        "uplink_capacity": "number",
        "uplink_chunk_size": "json",
        "write_buffer_size": "number"
      },
      "sensitive_properties": [
        "private_key",
        "mask_password",
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_mux_max_connections": "客户端最多建几条物理 TCP，流平摊在上面；h2mux 实测 12–16 最好。留空用客户端默认。",
        "client_mux_padding": "开了客户端给开头几帧加随机填充，让流量特征不那么好认，多一点流量；不开也能连。",
        "client_mux_protocol": "只进订阅：Clash Meta、sing-box 客户端把多条连接合进少数几条 TCP，省掉每次握手。节点端自动识别，不用改节点。VLESS 开了流控（Vision）时不能开。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "fallback": "选填，host:port。回落目标是一个明文 HTTP 站点，认证失败的探测会被转过去，让节点看起来像个普通网站；可以填本机（如 127.0.0.1:80 的本机 nginx），不能填内网地址。留空时回一个中性的 404 页面。只在 tcp 传输上生效。",
        "flow": "REALITY + tcp 时用 xtls-rprx-vision（默认）；普通 TLS + tcp 也可用；其它传输必须留空。",
        "grpc_path": "旧字段名，与 serviceName 二选一即可。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "mask": "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
        "mask_password": "mKCP 掩码选 mkcp-aes128gcm 时用的密码，客户端要填同一个。",
        "network": "数据在网络上的传输方式，不懂就保持默认。改成 ws、httpupgrade、grpc、xhttp 通常是为了套 CDN；客户端会从订阅里自动拿到同样的设置。",
        "network_settings.headers.Host": "请求头里的域名。套 CDN 时填 CDN 上绑定的域名，客户端会带上这个 Host。",
        "network_settings.mode": "XHTTP 的上下行传输方式，不懂就选 auto。",
        "network_settings.path": "WebSocket、HTTP 升级、XHTTP 的请求路径，例如 /ws。套 CDN 或反代时要和那边配的路径一致，客户端从订阅里自动拿到。",
        "network_settings.serviceName": "gRPC 服务名，节点和客户端必须相同；套 CDN 时与 CDN 上的 gRPC 路径一致。",
        "reality_settings.dest": "借用握手的真实公网站点，域名:端口，例如 www.apple.com:443；dest 需支持 TLS 1.3 + X25519。不能填 IP、localhost 或内网域名。要让客户端用上后量子（X25519MLKEM768），dest 也得支持它；节点会自测，结果在节点详情「协议参数」页。",
        "reality_settings.private_key": "REALITY 私钥：只保存在面板和节点上，读接口不再回显，不要外传。点「生成密钥对」会自动生成；编辑时留空表示不改。",
        "reality_settings.public_key": "与私钥配对的公钥，会写进用户订阅。点「生成密钥对」时与私钥一起更新，不要手改。",
        "reality_settings.server_name": "可填多个，用逗号分隔；每个用户的订阅按固定规则分到其中一个，分散特征。",
        "reality_settings.short_id": "必填，可填多个（逗号分隔），每个不超过 16 位十六进制；每个用户的订阅分到其中一个。",
        "tls": "缺省 2 · REALITY。选 1 · TLS 要证书（自动申请或手填）且传输不能是 xhttp；选 0 · 不加密时裸 tcp 能保存但是明文，只适合可信线路，走公网要换 ws / grpc 等传输套 CDN。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。",
        "utls": "客户端模仿的浏览器 TLS 指纹，订阅三种格式都会下发；留空按 chrome。",
        "ws_path": "旧字段名，与「路径」二选一即可。"
      },
      "note": "缺省是 REALITY + tcp + xtls-rprx-vision：目标站与 SNI 已预填常用值（不懂就保持不动），密钥对进到这一步会自动生成；也可选普通 TLS（1），证书可自动申请或手填；不加密时裸 tcp 能保存，但 UUID 和目标地址都是明文，只适合 IEPL 专线、国内段这类可信线路；走公网要换 ws / httpupgrade / grpc / xhttp 并套 CDN。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式",
          "default": "tcp"
        },
        {
          "path": "tls",
          "label": "加密",
          "default": 2,
          "option_labels": {
            "0": "0 · 不加密",
            "1": "1 · TLS",
            "2": "2 · REALITY"
          }
        },
        {
          "path": "flow",
          "label": "流控（flow）",
          "show_if": {
            "network": [
              "tcp",
              ""
            ],
            "tls": [
              "1",
              "2"
            ]
          },
          "default": "xtls-rprx-vision",
          "option_labels": {
            "": "留空"
          }
        },
        {
          "path": "utls",
          "label": "uTLS 指纹",
          "show_if": {
            "tls": [
              "1",
              "2"
            ]
          },
          "option_labels": {
            "": "留空（chrome）"
          }
        },
        {
          "path": "reality_settings.dest",
          "label": "REALITY 目标站（dest）",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "default": "www.apple.com:443",
          "placeholder": "www.apple.com:443"
        },
        {
          "path": "reality_settings.server_name",
          "label": "REALITY SNI",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "default": "www.apple.com",
          "placeholder": "www.apple.com"
        },
        {
          "path": "reality_settings.private_key",
          "label": "REALITY 私钥",
          "show_if": {
            "tls": [
              "2"
            ]
          }
        },
        {
          "path": "reality_settings.public_key",
          "label": "REALITY 公钥",
          "show_if": {
            "tls": [
              "2"
            ]
          }
        },
        {
          "path": "reality_settings.short_id",
          "label": "REALITY short_id",
          "show_if": {
            "tls": [
              "2"
            ]
          },
          "placeholder": "0a1b2c3d"
        },
        {
          "path": "network_settings.path",
          "label": "路径（path）",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2",
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "/ws"
        },
        {
          "path": "network_settings.headers.Host",
          "label": "Host 头",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2",
              "xhttp",
              "xhttp-h3",
              "grpc"
            ]
          },
          "placeholder": "cdn.example.com"
        },
        {
          "path": "network_settings.serviceName",
          "label": "gRPC serviceName",
          "show_if": {
            "network": [
              "grpc"
            ]
          },
          "placeholder": "grpc"
        },
        {
          "path": "network_settings.mode",
          "label": "XHTTP 模式",
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "ws_path",
          "label": "ws_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "ws"
            ]
          }
        },
        {
          "path": "grpc_path",
          "label": "grpc_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "grpc"
            ]
          }
        },
        {
          "path": "fallback",
          "label": "回落地址",
          "show_if": {
            "network": [
              "tcp",
              ""
            ]
          },
          "placeholder": "127.0.0.1:80"
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          }
        },
        {
          "path": "mask",
          "label": "mKCP 掩码",
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "none 或 mkcp-aes128gcm"
        },
        {
          "path": "mask_password",
          "label": "掩码密码",
          "show_if": {
            "mask": [
              "mkcp-aes128gcm"
            ],
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "mtu",
          "label": "MTU",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "tti",
          "label": "TTI（毫秒）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "uplink_capacity",
          "label": "上行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 5"
        },
        {
          "path": "downlink_capacity",
          "label": "下行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 20"
        },
        {
          "path": "congestion",
          "label": "拥塞控制",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "read_buffer_size",
          "label": "读缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "write_buffer_size",
          "label": "写缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "headers",
          "label": "自定义响应头",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "{\"X-Foo\":\"bar\"}"
        },
        {
          "path": "sc_max_each_post_bytes",
          "label": "每次上行最大字节",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "1000000 或 \"500000-1000000\""
        },
        {
          "path": "sc_min_posts_interval_ms",
          "label": "上行最小间隔（毫秒）",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "sc_max_buffered_posts",
          "label": "最多缓存的上行包",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "sc_stream_up_server_secs",
          "label": "stream-up 保活秒数",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "\"20-80\""
        },
        {
          "path": "session_placement",
          "label": "session 位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "session_key",
          "label": "session 键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "seq_placement",
          "label": "seq 位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "seq_key",
          "label": "seq 键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_http_method",
          "label": "上行 HTTP 方法",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_data_placement",
          "label": "上行数据位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_data_key",
          "label": "上行数据键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_chunk_size",
          "label": "上行分块大小",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "server_max_header_bytes",
          "label": "服务端最大头部字节",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "client_mux_protocol",
          "label": "多路复用（客户端）",
          "advanced": true,
          "option_labels": {
            "": "关闭",
            "h2mux": "h2mux（推荐）"
          }
        },
        {
          "path": "client_mux_max_connections",
          "label": "最大连接数",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          },
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_mux_padding",
          "label": "填充",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    },
    {
      "node_type": "vmess",
      "version": 1,
      "status": "stable",
      "required": [],
      "allowed_properties": [
        "network",
        "tls",
        "utls",
        "network_settings.path",
        "network_settings.headers.Host",
        "network_settings.serviceName",
        "network_settings.mode",
        "ws_path",
        "grpc_path",
        "headers",
        "sc_max_each_post_bytes",
        "sc_min_posts_interval_ms",
        "sc_max_buffered_posts",
        "sc_stream_up_server_secs",
        "session_placement",
        "session_key",
        "seq_placement",
        "seq_key",
        "uplink_http_method",
        "uplink_data_placement",
        "uplink_data_key",
        "uplink_chunk_size",
        "server_max_header_bytes",
        "cert_path",
        "key_path",
        "mtu",
        "tti",
        "uplink_capacity",
        "downlink_capacity",
        "congestion",
        "read_buffer_size",
        "write_buffer_size",
        "mask",
        "mask_password",
        "security",
        "cert_mode",
        "tls_settings.server_name",
        "tls_settings.allow_insecure",
        "cert_challenge",
        "dns_provider",
        "dns_env",
        "client_mux_protocol",
        "client_mux_max_connections",
        "client_mux_padding",
        "bandwidth_limit_mbps",
        "listen_ip"
      ],
      "enums": {
        "cert_challenge": [
          "http",
          "dns"
        ],
        "cert_mode": [
          "self",
          "acme",
          "file"
        ],
        "client_mux_protocol": [
          "h2mux",
          "smux",
          "yamux"
        ],
        "dns_provider": [
          "alidns",
          "bunny",
          "cloudflare",
          "desec",
          "digitalocean",
          "duckdns",
          "gandi",
          "godaddy",
          "hetzner",
          "namecheap",
          "namesilo",
          "netlify",
          "ovh",
          "porkbun",
          "tencentcloud",
          "vultr"
        ],
        "mode": [
          "auto",
          "packet-up",
          "stream-up",
          "stream-one",
          "stream-down"
        ],
        "network": [
          "tcp",
          "ws",
          "httpupgrade",
          "grpc",
          "h2",
          "xhttp",
          "xhttp-h3",
          "mkcp"
        ],
        "security": [
          "none",
          "zero",
          "aes-128-gcm",
          "chacha20-poly1305",
          "auto"
        ],
        "seq_placement": [
          "path",
          "query",
          "header",
          "cookie"
        ],
        "session_placement": [
          "path",
          "query",
          "header",
          "cookie"
        ],
        "tls": [
          "0",
          "1"
        ],
        "uplink_data_placement": [
          "body",
          "query",
          "header",
          "cookie"
        ],
        "uplink_http_method": [
          "GET",
          "POST"
        ],
        "utls": [
          "chrome",
          "firefox",
          "safari",
          "ios",
          "android",
          "edge",
          "360",
          "qq",
          "random"
        ]
      },
      "property_types": {
        "bandwidth_limit_mbps": "number",
        "client_mux_max_connections": "number",
        "client_mux_padding": "boolean",
        "congestion": "boolean",
        "dns_env": "json",
        "downlink_capacity": "number",
        "headers": "json",
        "mtu": "number",
        "read_buffer_size": "number",
        "sc_max_buffered_posts": "number",
        "sc_max_each_post_bytes": "json",
        "sc_min_posts_interval_ms": "json",
        "sc_stream_up_server_secs": "json",
        "server_max_header_bytes": "number",
        "tls": "number",
        "tls_settings.allow_insecure": "boolean",
        "tti": "number",
        "uplink_capacity": "number",
        "uplink_chunk_size": "json",
        "write_buffer_size": "number"
      },
      "sensitive_properties": [
        "dns_env"
      ],
      "hints": {
        "bandwidth_limit_mbps": "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。",
        "cert_challenge": "HTTP-01：节点机 80 端口必须能从公网访问，域名要解析到节点机，IP 也能申请。DNS-01：节点端通过 DNS 托管商的 API 写验证用的 TXT 记录，不占用 80 端口，节点在 NAT 或 CDN 后面也行；只能给域名申请，不能给 IP。",
        "cert_mode": "自签（缺省）：面板自动生成长期自签证书，订阅带指纹，客户端只认这一张，全程不用填。自动申请：节点向 Let's Encrypt 申请并续期（缺省 HTTP-01，要 80 端口通公网；证书名用客户端 SNI，没填用节点地址），选它即同意其订户协议（https://letsencrypt.org/repository/）。手填：自己把证书放到节点机，填路径。",
        "cert_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/fullchain.pem（见 docs/node-certificates.md）。",
        "client_mux_max_connections": "客户端最多建几条物理 TCP，流平摊在上面；h2mux 实测 12–16 最好。留空用客户端默认。",
        "client_mux_padding": "开了客户端给开头几帧加随机填充，让流量特征不那么好认，多一点流量；不开也能连。",
        "client_mux_protocol": "只进订阅：Clash Meta、sing-box 客户端把多条连接合进少数几条 TCP，省掉每次握手。节点端自动识别，不用改节点。VLESS 开了流控（Vision）时不能开。",
        "dns_env": "JSON 对象，键是托管商的环境变量名，值是密钥，例如 Cloudflare：{\"CLOUDFLARE_DNS_API_TOKEN\":\"…\"}；阿里云：ALICLOUD_ACCESS_KEY + ALICLOUD_SECRET_KEY；腾讯云：TENCENTCLOUD_SECRET_ID + TENCENTCLOUD_SECRET_KEY。凭据只会下发到这个节点所在的服务器、只保存在节点进程内存里，保存后读接口不再回显；编辑时留空表示不改。",
        "dns_provider": "域名的 DNS 解析托管在哪家。需要下面「托管商凭据」里的 API 密钥有改这个域名解析记录的权限。",
        "grpc_path": "旧字段名，与 serviceName 二选一即可。",
        "key_path": "绝对路径，放在 /etc/pandora-native/certs/ 下，例如 /etc/pandora-native/certs/example.com/privkey.pem。",
        "listen_ip": "多 IP 机器上只在这个本机 IP 上收连接（回包也从它发出），配合出站的「源 IP」做到哪个 IP 进、哪个 IP 出。填本机网卡上的 IPv4 或 IPv6 地址；留空监听本机全部地址。同一台服务器的端口照旧不能重复。",
        "mask": "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
        "mask_password": "mKCP 掩码选 mkcp-aes128gcm 时用的密码，客户端要填同一个。",
        "network": "VMess 不开 TLS 时：建议用 ws / httpupgrade / grpc / xhttp 并套 CDN 或 TLS 反代；裸 tcp 能保存，但特征明显、容易被识别封锁。选 1 · 普通 TLS 后由节点自己带证书。",
        "network_settings.headers.Host": "请求头里的域名。套 CDN 时填 CDN 上绑定的域名，客户端会带上这个 Host。",
        "network_settings.mode": "XHTTP 的上下行传输方式，不懂就选 auto。",
        "network_settings.path": "WebSocket、HTTP 升级、XHTTP 的请求路径，例如 /ws。套 CDN 或反代时要和那边配的路径一致，客户端从订阅里自动拿到。",
        "network_settings.serviceName": "gRPC 服务名，节点和客户端必须相同；套 CDN 时与 CDN 上的 gRPC 路径一致。",
        "security": "VMess 的数据加密算法，缺省 auto 即可，客户端会自动协商。",
        "tls": "VMess 不支持 REALITY，只有 0 · 不加密 与 1 · TLS 两项；选 1 · TLS 要证书（自动申请或手填）。",
        "tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
        "tls_settings.server_name": "只进订阅，告诉客户端握手用的域名。",
        "ws_path": "旧字段名，与「路径」二选一即可。"
      },
      "note": "VMess 自带加密，不开 TLS 也能用：建议用 ws / httpupgrade / grpc / xhttp 并套 CDN 或 TLS 反代；裸 tcp 能保存，但特征明显、容易被识别封锁。要节点自己带 TLS，加密选 1 · TLS，证书可自动申请或手填。",
      "fields": [
        {
          "path": "network",
          "label": "传输方式"
        },
        {
          "path": "tls",
          "label": "加密",
          "default": 0,
          "option_labels": {
            "0": "0 · 不加密",
            "1": "1 · TLS"
          }
        },
        {
          "path": "security",
          "label": "加密方式",
          "option_labels": {
            "": "默认"
          }
        },
        {
          "path": "utls",
          "label": "uTLS 指纹",
          "advanced": true,
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "option_labels": {
            "": "留空（chrome）"
          }
        },
        {
          "path": "network_settings.path",
          "label": "路径（path）",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2",
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "/ws"
        },
        {
          "path": "network_settings.headers.Host",
          "label": "Host 头",
          "show_if": {
            "network": [
              "ws",
              "httpupgrade",
              "h2",
              "xhttp",
              "xhttp-h3",
              "grpc"
            ]
          },
          "placeholder": "cdn.example.com"
        },
        {
          "path": "network_settings.serviceName",
          "label": "gRPC serviceName",
          "show_if": {
            "network": [
              "grpc"
            ]
          },
          "placeholder": "grpc"
        },
        {
          "path": "network_settings.mode",
          "label": "XHTTP 模式",
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "ws_path",
          "label": "ws_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "ws"
            ]
          }
        },
        {
          "path": "grpc_path",
          "label": "grpc_path（兼容字段）",
          "advanced": true,
          "show_if": {
            "network": [
              "grpc"
            ]
          }
        },
        {
          "path": "cert_mode",
          "label": "证书来源",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "default": "self",
          "option_labels": {
            "acme": "自动申请（Let's Encrypt）",
            "file": "手填证书路径",
            "self": "自签（自动，客户端按指纹校验）"
          }
        },
        {
          "path": "cert_challenge",
          "label": "验证方式",
          "show_if": {
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "default": "http",
          "option_labels": {
            "": "默认（HTTP-01）",
            "dns": "DNS-01（托管商 API，免 80 端口）",
            "http": "HTTP-01（要 80 端口）"
          }
        },
        {
          "path": "dns_provider",
          "label": "DNS 托管商",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "option_labels": {
            "": "请选择托管商",
            "alidns": "阿里云 DNS",
            "bunny": "Bunny",
            "cloudflare": "Cloudflare",
            "desec": "deSEC",
            "digitalocean": "DigitalOcean",
            "duckdns": "DuckDNS",
            "gandi": "Gandi",
            "godaddy": "GoDaddy",
            "hetzner": "Hetzner",
            "namecheap": "Namecheap",
            "namesilo": "NameSilo",
            "netlify": "Netlify",
            "ovh": "OVH",
            "porkbun": "Porkbun",
            "tencentcloud": "腾讯云 DNSPod",
            "vultr": "Vultr"
          }
        },
        {
          "path": "dns_env",
          "label": "托管商凭据",
          "show_if": {
            "cert_challenge": [
              "dns"
            ],
            "cert_mode": [
              "acme"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "{\"CLOUDFLARE_DNS_API_TOKEN\":\"...\"}"
        },
        {
          "path": "cert_path",
          "label": "证书路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/fullchain.pem"
        },
        {
          "path": "key_path",
          "label": "私钥路径",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          },
          "placeholder": "/etc/pandora-native/certs/example.com/privkey.pem"
        },
        {
          "path": "tls_settings.server_name",
          "label": "客户端 SNI",
          "show_if": {
            "tls": [
              "1"
            ]
          },
          "placeholder": "example.com"
        },
        {
          "path": "tls_settings.allow_insecure",
          "label": "允许不安全证书",
          "show_if": {
            "cert_mode": [
              "file"
            ],
            "tls": [
              "1"
            ]
          }
        },
        {
          "path": "mask",
          "label": "mKCP 掩码",
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "none 或 mkcp-aes128gcm"
        },
        {
          "path": "mask_password",
          "label": "掩码密码",
          "show_if": {
            "mask": [
              "mkcp-aes128gcm"
            ],
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "mtu",
          "label": "MTU",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "tti",
          "label": "TTI（毫秒）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "uplink_capacity",
          "label": "上行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 5"
        },
        {
          "path": "downlink_capacity",
          "label": "下行容量（MB/s）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          },
          "placeholder": "留空按 20"
        },
        {
          "path": "congestion",
          "label": "拥塞控制",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "read_buffer_size",
          "label": "读缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "write_buffer_size",
          "label": "写缓冲（MB）",
          "advanced": true,
          "show_if": {
            "network": [
              "mkcp"
            ]
          }
        },
        {
          "path": "headers",
          "label": "自定义响应头",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "{\"X-Foo\":\"bar\"}"
        },
        {
          "path": "sc_max_each_post_bytes",
          "label": "每次上行最大字节",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "1000000 或 \"500000-1000000\""
        },
        {
          "path": "sc_min_posts_interval_ms",
          "label": "上行最小间隔（毫秒）",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "sc_max_buffered_posts",
          "label": "最多缓存的上行包",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "sc_stream_up_server_secs",
          "label": "stream-up 保活秒数",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          },
          "placeholder": "\"20-80\""
        },
        {
          "path": "session_placement",
          "label": "session 位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "session_key",
          "label": "session 键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "seq_placement",
          "label": "seq 位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "seq_key",
          "label": "seq 键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_http_method",
          "label": "上行 HTTP 方法",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_data_placement",
          "label": "上行数据位置",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_data_key",
          "label": "上行数据键名",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "uplink_chunk_size",
          "label": "上行分块大小",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "server_max_header_bytes",
          "label": "服务端最大头部字节",
          "advanced": true,
          "show_if": {
            "network": [
              "xhttp",
              "xhttp-h3"
            ]
          }
        },
        {
          "path": "client_mux_protocol",
          "label": "多路复用（客户端）",
          "advanced": true,
          "option_labels": {
            "": "关闭",
            "h2mux": "h2mux（推荐）"
          }
        },
        {
          "path": "client_mux_max_connections",
          "label": "最大连接数",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          },
          "placeholder": "留空用客户端默认"
        },
        {
          "path": "client_mux_padding",
          "label": "填充",
          "advanced": true,
          "show_if": {
            "client_mux_protocol": [
              "h2mux",
              "smux",
              "yamux"
            ]
          }
        },
        {
          "path": "bandwidth_limit_mbps",
          "label": "节点总带宽上限（Mbps）",
          "advanced": true,
          "placeholder": "留空不限，如 300"
        },
        {
          "path": "listen_ip",
          "label": "监听 IP",
          "advanced": true,
          "placeholder": "留空监听全部地址，如 203.0.113.9"
        }
      ]
    }
  ]
} as const
