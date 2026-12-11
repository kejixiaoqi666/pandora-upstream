// Package config 定义 pandora 的全部运行配置，由 viper 从配置文件与 PANDORA_ 前缀的环境变量加载。
//
// 秘密（Secret 类型的字段）只能来自环境变量或 *_FILE 指向的文件，写在配置文件里会启动失败。
// 后续模块需要的配置段在各自迁移时追加到这里。
package config

import (
	"net"
	"strconv"
	"time"
)

// Env 取值。
const (
	EnvDevelopment = "development"
	EnvTest        = "test"
	EnvProduction  = "production"
)

// Secret 是不会被打印出来的字符串。
type Secret string

func (Secret) String() string { return "***" }

// MarshalText 让日志与 JSON 输出里只出现占位符。
func (Secret) MarshalText() ([]byte, error) { return []byte("***"), nil }

// Reveal 返回原值，只在真正使用秘密的地方调用。
func (s Secret) Reveal() string { return string(s) }

type Config struct {
	Env           string        `mapstructure:"env"`
	PublicBaseURL string        `mapstructure:"public_base_url"`
	HTTP          HTTP          `mapstructure:"http"`
	GRPC          GRPC          `mapstructure:"grpc"`
	Database      Database      `mapstructure:"database"`
	Redis         Redis         `mapstructure:"redis"`
	Worker        Worker        `mapstructure:"worker"`
	Auth          Auth          `mapstructure:"auth"`
	RateLimit     RateLimit     `mapstructure:"ratelimit"`
	Secrets       Secrets       `mapstructure:"secrets"`
	Log           Log           `mapstructure:"log"`
	Subscription  Subscription  `mapstructure:"subscription"`
	Pdnd          Pdnd          `mapstructure:"pdnd"`
	Backup        Backup        `mapstructure:"backup"`
	GeoIP         GeoIP         `mapstructure:"geoip"`
	Observability Observability `mapstructure:"observability"`
	Defense       Defense       `mapstructure:"defense"`
}

// Defense 是节点防御体系的外部情报配置（DEF-602）。都不配置时灰名单没有数据来源，策略开着也不会下发任何规则。
type Defense struct {
	Greylist Greylist `mapstructure:"greylist"`
}

// Greylist 是外部情报灰名单的数据来源：公开名单（https 纯文本，每行一个地址或 CIDR）与 CrowdSec 本地 API。
// 命中的来源在节点上只会被降级（L2 / L3），不会被封禁；是否下发由数据库里的 greylist 策略（off / monitor / enforce）决定。
type Greylist struct {
	Lists    []GreylistList `mapstructure:"lists"`
	CrowdSec CrowdSec       `mapstructure:"crowdsec"`
}

// GreylistList 是一个公开名单。Name 小写字母数字下划线 1～24 位；Level 是命中后放在哪一级（2 降级 / 3 拖延）。
type GreylistList struct {
	Name  string `mapstructure:"name"`
	URL   string `mapstructure:"url"`
	Level int    `mapstructure:"level"`
}

// CrowdSec 是本地 API（LAPI）的拦截器接入：地址与拦截器密钥（`cscli bouncers add` 得到）。两者要么都配要么都不配。
type CrowdSec struct {
	URL    string `mapstructure:"url"`
	APIKey Secret `mapstructure:"api_key"`
}

type HTTP struct {
	Public HTTPServer `mapstructure:"public"`
	Admin  HTTPServer `mapstructure:"admin"`
	Ops    HTTPOps    `mapstructure:"ops"`
}

// DefaultOpsSocket 是本机运维套接字在面板机上的路径：serve 的 systemd 单元经 PANDORA_HTTP_OPS_SOCKET 给它，
// pandora fleet 的 --socket 缺省连它（单元的路径、运行目录与这里同值由 ops_socket_test.go 钉住）。
const DefaultOpsSocket = "/run/pandora/ops.sock"

// HTTPOps 是本机运维入口：serve 在一个 unix 套接字上只挂机群升级那几个接口，不登录，
// 谁连得上由套接字文件的属主与权限（0600，面板账号）决定，所以只有 root 与面板账号能用。
type HTTPOps struct {
	// Socket 是套接字文件的绝对路径；为空不监听（缺省）。
	Socket string `mapstructure:"socket"`
}

type HTTPServer struct {
	Addr              string        `mapstructure:"addr"`
	ReadHeaderTimeout time.Duration `mapstructure:"read_header_timeout"`
	ReadTimeout       time.Duration `mapstructure:"read_timeout"`
	WriteTimeout      time.Duration `mapstructure:"write_timeout"`
	IdleTimeout       time.Duration `mapstructure:"idle_timeout"`
	// RequestTimeout 是普通请求的 ctx 期限；SSE 端点豁免。
	RequestTimeout time.Duration `mapstructure:"request_timeout"`
	// MaxConcurrency 是同时处理的请求上限，超出回 503。
	MaxConcurrency int    `mapstructure:"max_concurrency"`
	PprofAddr      string `mapstructure:"pprof_addr"`
}

type GRPC struct {
	Node GRPCServer `mapstructure:"node"`
}

type GRPCServer struct {
	// Addr 是监听地址（host:port）
	Addr string `mapstructure:"addr"`
	// PublicHost 是节点连面板用的主机名或 IP（进服务端证书 SAN 与安装命令）；为空时不起节点 gRPC（生产必填）
	PublicHost string `mapstructure:"public_host"`
	// PublicPort 是节点连面板用的端口；0 表示取 Addr 的端口（前面有端口映射时另设）
	PublicPort int `mapstructure:"public_port"`
	// ChannelAddr 是 WebSocket / HTTPS 通道的监听地址（host:port，缺省 :9444）；为空时不起这两条通道，只有 gRPC
	ChannelAddr string `mapstructure:"channel_addr"`
	// ChannelPublicPort 是节点连 WebSocket / HTTPS 通道用的端口；0 表示取 ChannelAddr 的端口
	ChannelPublicPort int `mapstructure:"channel_public_port"`
}

// EffectivePublicPort 返回 gRPC 对外端口：PublicPort 非 0 用它，否则取 Addr 的端口；Addr 解析不了返回 0。
func (g GRPCServer) EffectivePublicPort() int {
	if g.PublicPort != 0 {
		return g.PublicPort
	}
	return portOf(g.Addr)
}

// EffectiveChannelPort 返回 WebSocket / HTTPS 通道的对外端口；没开通道（ChannelAddr 为空）返回 0。
func (g GRPCServer) EffectiveChannelPort() int {
	if g.ChannelAddr == "" {
		return 0
	}
	if g.ChannelPublicPort != 0 {
		return g.ChannelPublicPort
	}
	return portOf(g.ChannelAddr)
}

// portOf 取 host:port 里的端口，解析不了或不在 1–65535 返回 0。
func portOf(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

// Database 的连接串交给 pgx 解析：pgx 还会自己读 PG* 环境变量补连接串里没写的参数，
// 其中 PGSSLCERTMODE 登记在 db.WarnDriverEnv（设了就告警）；连接串里写了 sslcertmode 时以连接串为准。
type Database struct {
	URL Secret `mapstructure:"url"`
	// MigrationURL 只在 migrate 子命令里使用（表属主角色）。
	MigrationURL Secret `mapstructure:"migration_url"`
	MaxConns     int    `mapstructure:"max_conns"`
}

type Redis struct {
	URL      Secret `mapstructure:"url"`
	PoolSize int    `mapstructure:"pool_size"`
	// OpTimeout 同时用作读、写、拨号、等连接池的超时，并打开 ContextTimeoutEnabled。
	OpTimeout time.Duration `mapstructure:"op_timeout"`
}

type Worker struct {
	Concurrency     int           `mapstructure:"concurrency"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`
	PprofAddr       string        `mapstructure:"pprof_addr"`
	// MetricsAddr 是 worker 进程的 Prometheus 指标端点（GET /metrics）的监听地址；空表示不开。只许回环或私网地址（RFC 1918、IPv6 ULA）
	MetricsAddr string `mapstructure:"metrics_addr"`
}

type Auth struct {
	AccessTTL        time.Duration `mapstructure:"access_ttl"`
	PublicSessionTTL time.Duration `mapstructure:"public_session_ttl"`
	AdminSessionTTL  time.Duration `mapstructure:"admin_session_ttl"`
	AdminIdleTimeout time.Duration `mapstructure:"admin_idle_timeout"`
	// 两个域各一把当前密钥，可选一把上一代密钥（只验不签），用于轮换。
	PublicJWTSecret         Secret       `mapstructure:"public_jwt_secret"`
	PublicJWTPreviousSecret Secret       `mapstructure:"public_jwt_previous_secret"`
	AdminJWTSecret          Secret       `mapstructure:"admin_jwt_secret"`
	AdminJWTPreviousSecret  Secret       `mapstructure:"admin_jwt_previous_secret"`
	PasswordHash            PasswordHash `mapstructure:"password_hash"`
}

type PasswordHash struct {
	PublicConcurrency int           `mapstructure:"public_concurrency"`
	AdminConcurrency  int           `mapstructure:"admin_concurrency"`
	QueueTimeout      time.Duration `mapstructure:"queue_timeout"`
}

type RateLimit struct {
	IPPerMin   int `mapstructure:"ip_per_min"`
	AuthPerMin int `mapstructure:"auth_per_min"`
}

type Secrets struct {
	// MasterKey 是 base64 编码、至少 32 字节的根密钥，只经 HKDF 派生子密钥使用。
	MasterKey Secret `mapstructure:"master_key"`
	// OpsToken 是运维令牌（可选，至少 32 字节）：请求头 X-Pandora-Ops 带它的请求标成运维，防御不计、统计不算（httpx.OpsMark）。
	// 空 = 不认任何运维请求。
	OpsToken Secret `mapstructure:"ops_token"`
}

type Log struct {
	Level string `mapstructure:"level"`
	// File 为空时只写 stderr。
	File       string `mapstructure:"file"`
	MaxSizeMB  int    `mapstructure:"max_size_mb"`
	MaxBackups int    `mapstructure:"max_backups"`
	MaxAgeDays int    `mapstructure:"max_age_days"`
	Compress   bool   `mapstructure:"compress"`
}

// Subscription 是订阅渲染的可配项。
type Subscription struct {
	// DoHBaseURL 是伪装域名私有 DoH 对外的 https 地址前缀（只到主机与端口）；空时 DoH 走订阅链接所在的域名
	DoHBaseURL string `mapstructure:"doh_base_url"`
	// DoHBackupBaseURLs 是备用私有 DoH 的 https 地址前缀（同 doh_base_url 的形式）：转发到同一个面板，订阅令牌通用；
	// Clash Meta 与 Stash 把它们和主 DoH 一起写进解析列表（谁先答用谁）。空表示没有备用
	DoHBackupBaseURLs []string `mapstructure:"doh_backup_base_urls"`
	// DNSBackupServers 是备用明文 DNS（udp://主机:端口 或 tcp://主机:端口），只答伪装域名、不认令牌；只写进 Clash Meta
	DNSBackupServers []string `mapstructure:"dns_backup_servers"`
	// DoHLimitPerHour 是每份订阅凭据每小时的私有 DoH 查询上限；多人共用一份凭据时调大
	DoHLimitPerHour int     `mapstructure:"doh_limit_per_hour"`
	Singbox         Singbox `mapstructure:"singbox"`
}

// Singbox 是 sing-box 订阅附带模板的可配项；规则集前缀为空用缺省（SagerNet 公开发布的规则集）。
type Singbox struct {
	// GeositeURLPrefix / GeoIPURLPrefix 是规则集地址前缀：https、以 / 结尾，换镜像时改
	GeositeURLPrefix string `mapstructure:"geosite_url_prefix"`
	GeoIPURLPrefix   string `mapstructure:"geoip_url_prefix"`
	// BlockAds 为真时按广告域名规则集拦截
	BlockAds bool `mapstructure:"block_ads"`
}

// Pdnd 是节点端一键安装的分发配置。
type Pdnd struct {
	// DistDir 是节点端二进制 pandora-native-linux-{amd64,arm64} 的存放目录（发布包的 pdnd-dist/），绝对路径
	DistDir string `mapstructure:"dist_dir"`
}

// Backup 是系统状态页探测备份产物用的配置；备份本身由部署脚本的定时任务做，面板只读目录。
type Backup struct {
	// Dir 是加密备份所在目录（绝对路径）；为空表示没配置，系统状态页报「读不到」并给提示
	Dir string `mapstructure:"dir"`
}

// GeoIP 是 IP 归属地离线库配置；ip2region xdb 文件绝对路径；没有文件时归属地留空、不报错。
type GeoIP struct {
	IPv4DB string `mapstructure:"ipv4_db"`
	IPv6DB string `mapstructure:"ipv6_db"`
	// QQWryDB 是纯真 qqwry.dat 路径，用于后台 IP 画像的「归属单位」并参与国家表决；缺省为空（不启用），写了路径且文件在才打开。
	QQWryDB string `mapstructure:"qqwry_db"`
	// CityDB / ASNDB 是外部 MMDB 兜底库（DB-IP Lite 城市库与 ASN 库）路径：ip2region 与纯真缺项时补国家、省、城市、运营商，
	// 只用于展示，不进判定。空或文件不在就不用；月更由 deploy/update-geoip.sh 原子替换，进程自己检测并换新。
	CityDB string `mapstructure:"city_db"`
	ASNDB  string `mapstructure:"asn_db"`
}

// Observability 是 serve 进程的观测配置。
type Observability struct {
	// MetricsAddr 是 Prometheus 指标端点（GET /metrics）的监听地址；空表示不开。只许回环或私网地址（RFC 1918、IPv6 ULA）
	MetricsAddr string `mapstructure:"metrics_addr"`
}
