// Package v6core 将 V6 纯 Rattle 内核（rn_server_bin）作为受监管的外部子进程，
// 实现 core.Core 与停机排空接口，复用 pdnd 现有 mTLS/gRPC/缓存/证书/流量幂等体系。
package v6core

import (
	"crypto/tls"
	"fmt"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// ExpectedABIVersion 是 V6 Layer 0 约定的二进制 --abi-version 十六进制版本号。
const ExpectedABIVersion = "0x00010000"

// ExpectedManifestABIVersion 是发布清单（manifest.json / pdnd-manifest.json）中
// v6_core.abi_version 的缺省标识，必须与 pdnd/release/build.sh 的 V6_ABI_VERSION 缺省值一致。
const ExpectedManifestABIVersion = "v6-abi-1"

// manifestABIToBinaryABI 定义清单 ABI 标识到内核二进制 --abi-version 的权威映射。
var manifestABIToBinaryABI = map[string]string{
	ExpectedManifestABIVersion: ExpectedABIVersion,
}

// ValidateManifestABI 校验清单中的 v6_core.abi_version 标识，并返回对应的二进制 --abi-version。
// 空值、带空白字符或未知标识一律拒收，避免发布端与运行端静默漂移。
func ValidateManifestABI(manifestABI string) (string, error) {
	if manifestABI == "" {
		return "", fmt.Errorf("v6core: manifest abi_version 为空（期望 %q）", ExpectedManifestABIVersion)
	}
	binaryABI, ok := manifestABIToBinaryABI[manifestABI]
	if !ok {
		return "", fmt.Errorf("v6core: 不支持的 manifest abi_version %q（期望 %q）", manifestABI, ExpectedManifestABIVersion)
	}
	return binaryABI, nil
}

// UsersProto 标识写入 --users-file 时的协议凭据格式。
type UsersProto string

const (
	UsersProtoVLESS           UsersProto = "vless"
	UsersProtoAnyTLS          UsersProto = "anytls"
	UsersProtoTrojan          UsersProto = "trojan"
	UsersProtoHysteria2       UsersProto = "hysteria2"
	UsersProtoSS2022AES       UsersProto = "ss2022_aes"
	UsersProtoTUIC            UsersProto = "tuic"
	UsersProtoHY3             UsersProto = "hy3"
	UsersProtoFless           UsersProto = "fless"
	UsersProtoFraw            UsersProto = "fraw"
	UsersProtoNaive           UsersProto = "naive"
	UsersProtoMieru           UsersProto = "mieru"
	UsersProtoTsubasa         UsersProto = "tsubasa"
	UsersProtoVMess           UsersProto = "vmess"
	UsersProtoSSClassicAES128 UsersProto = "ss_classic_aes128"
	UsersProtoSOCKS           UsersProto = "socks"
	UsersProtoHTTP            UsersProto = "http"
)

// CertSpec 描述翻译后的入站证书来源（file / self / acme / none）。
type CertSpec struct {
	Mode       string // "", "file", "self", "acme"
	CertPath   string // file 模式的本地证书路径
	KeyPath    string // file 模式的本地私钥路径
	CertPEM    []byte // self 模式内联证书 PEM
	KeyPEM     []byte // self 模式内联私钥 PEM
	Identifier string // acme 模式的证书标识符
}

// SecretFile 描述需要写入 0700 目录内 0600 原子文件的辅助密钥材料（REALITY 私钥、obfs 口令等）。
type SecretFile struct {
	Flag    string // 传给 rn_server_bin 的参数名，例如 --reality-private-key-file
	Name    string // 文件名（不含路径分隔符），例如 reality.key
	Content []byte // 文件原始内容，写盘后由 0600 保护，严禁进 argv 或日志
}

// TranslatedInbound 是严格白名单校验与翻译后的 V6 入站启动规格。
type TranslatedInbound struct {
	ClassicPassword string
	Protocol        string     // 规范化后的面板协议名（vless / anytls / trojan / hysteria2 / shadowsocks / tuic / hy3 / fless / fraw / naive / mieru / tsubasa / vmess / shadowtls / socks / http）
	UsersProto      UsersProto // --users-file 凭据格式种类
	ListenIP        string     // IPv4 地址（0.0.0.0 或具体 IPv4）
	Port            int        // 主监听端口
	Network         string     // "tcp" 或 "udp"（供就绪探活使用）
	Args            []string   // 不含密文文件路径与 --users-file 的固定 CLI 参数
	NeedsTLS        bool       // 是否需要向子进程传 --tls13-cert / --tls13-key
	Cert            CertSpec   // 证书来源
	SecretFiles     []SecretFile
	ExtraSecrets    []string
	RealityDest     string // REALITY dest（domain:port 或 ipv4:port），启动前解析为 IPv4:port 传给 --reality-fallback
	VLESSFlow       string // 仅 vless（REALITY 或 TLS）使用：""、"none" 或 "xtls-rprx-vision"
	SS2022Method    string // 仅 shadowsocks 2022 使用
	SS2022KeyLen    int    // 16 或 32
	SS2022ServerB64 string // 服务端 iPSK base64（严禁进日志）
	ConfigHash      string // 规范化后的入站配置摘要（不含用户表）
}

// RejectedUser 记录因不支持的用户级限制被单独拒收放行的用户。
type RejectedUser struct {
	UID    int64
	Reason string
}

// PartitionedUsers 将一批用户分为可放行（无不支持限制）与被拒收（带限速或 conn_limit）两组。
type PartitionedUsers struct {
	Accepted []core.User
	Rejected []RejectedUser
}

// UserLimitsRejectedError 表示名单中存在不支持限制（如 speed_limit_kbps / conn_limit）的用户；
// 合法用户与删除操作已生效，被拒用户单独不放行，并返回给 pdnd/node 触发 UsersAck(ok=false)。
type UserLimitsRejectedError struct {
	Rejected []RejectedUser
	Preload  bool // 为 true 时实现 UsersPreloadFailed()，用于 ApplyInboundWithUsers
}

func (e *UserLimitsRejectedError) Error() string {
	parts := make([]string, 0, len(e.Rejected))
	for _, r := range e.Rejected {
		parts = append(parts, fmt.Sprintf("uid=%d(%s)", r.UID, r.Reason))
	}
	return "v6core: 拒绝含不支持限制的用户，已单独不放行: " + strings.Join(parts, ", ")
}

// UsersPreloadFailed 配合 pdnd/node/config_apply.go 的 isUsersPreloadError：
// 入站已正常拉起、合法用户已生效，仅标记名单需面板重同步/报错，不回滚入站。
func (e *UserLimitsRejectedError) UsersPreloadFailed() bool { return e.Preload }

// ResolvedCert 是已落盘的 0600 证书/私钥路径与到期信息。
type ResolvedCert struct {
	CertPath string
	KeyPath  string
	KeyPEM   []byte
	NotAfter time.Time
	Digest   string // 证书内容 SHA-256，用于检测证书文件或 ACME 证书更新
}

// Redactor 负责对子进程日志与报错文本脱敏，屏蔽所有已知用户凭据、私钥、obfs 密钥及通用 UUID/长密钥模式。
type Redactor interface {
	SetSecrets(secrets []string)
	Redact(text string) string
}

// CertResolver 抽象对 core.CertSource 的查询，供 translate/users_file 阶段与 engine 阶段复用。
type CertResolver interface {
	Certificate(identifier string) (*tls.Certificate, bool)
}
