// Package crypto 提供主密钥派生、HMAC 与 AES-GCM 封存。
package crypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"golang.org/x/crypto/hkdf"
)

// HKDF info 串（域分隔，勿复用）。
const (
	InfoSeal         = "pandora/seal/v1"
	InfoHMACIP       = "pandora/hmac/ip/v1"
	InfoHMACIdentity = "pandora/hmac/identity/v1"
	InfoHMACSubAudit = "pandora/hmac/sub-audit/v1"
	InfoHMACNotify   = "pandora/hmac/notify/v1"
	InfoHMACGiftCard = "pandora/hmac/giftcard/v1"
	// InfoHMACIdempotency 是幂等请求指纹（落库的请求体摘要）
	InfoHMACIdempotency = "pandora/hmac/idempotency/v1"
	// InfoHMACNodeDevice 是节点在线设备键（IPv4 地址 / IPv6 /64）：IPv4 只有 2^32 个，不加密钥的摘要可穷举还原
	InfoHMACNodeDevice = "pandora/hmac/node-device/v1"
	// InfoSS2022ServerPSK 是 Shadowsocks 2022 节点的服务端身份密钥（iPSK）：HKDF 的 info 后接 0x00、方法名、0x00、节点 id 的 16 字节，不存库
	InfoSS2022ServerPSK = "pandora/ss2022/server-psk/v1"
	// InfoChainLinkUser 是入口链式组内部链路的服务账号 UUID（入口节点拿它当 SS2022 用户去连落地）：HKDF 的 info 后接 0x00 与链路节点 id 的 16 字节，不存库
	InfoChainLinkUser = "pandora/chain/link-user/v1"
	// InfoHMACSubProbe 是订阅域名探测票据的签名（绑账号与所在域名组版本，5 分钟有效）
	InfoHMACSubProbe = "pandora/hmac/sub-probe/v1"
	// InfoHMACRefresh 派生每一代 refresh 随机串（auth 的 refreshSecret）：宽限内能重算出当前那一枚，旧代再出现认得出真伪
	InfoHMACRefresh = "pandora/hmac/refresh/v1"
	// InfoHMACSubWatermark 是订阅水印：每份凭据一个固定的标记，嵌进订阅正文，泄露出去的配置据此查回账号
	InfoHMACSubWatermark = "pandora/hmac/sub-watermark/v1"
	// InfoHMACSubSNIMark 是专属 SNI 短码：每份凭据一个，拼进 hy2/tuic 线路的 SNI，节点日志里的 SNI 据此查回账号
	InfoHMACSubSNIMark = "pandora/hmac/sub-sni-mark/v1"
	// InfoHMACSubSIDMark 是 Reality 专属 short_id 的凭据码：每份凭据 4 字节，接在节点原 short_id 后面，节点日志里的 short_id 据此查回账号
	InfoHMACSubSIDMark = "pandora/hmac/sub-sid-mark/v1"
	// InfoHMACResellerGiftCard 是分销礼品卡的卡密与客户管理编号的查找哈希（与平台礼品卡的 InfoHMACGiftCard 分开）
	InfoHMACResellerGiftCard = "pandora/hmac/reseller-giftcard/v1"
	// InfoHMACChurnReason 是过期召回邮件里「没续原因」链接的签名：只能给那一份那一期记一次原因，做不了别的事
	InfoHMACChurnReason = "pandora/hmac/churn-reason/v1"
	// InfoHMACResellerStorefront 是分销商分站订单给客户的查单凭据：按订单 id 算，库里不存，只能看与付这一张分站单
	InfoHMACResellerStorefront = "pandora/hmac/reseller-storefront/v1"
)

const minMasterLen = 32

// Keys 持有主密钥材料，用于 HKDF 派生与 HMAC。
type Keys struct {
	master []byte
}

// NewKeys 从 base64 编码的主密钥构造 Keys；解码后少于 32 字节则报错。
func NewKeys(masterB64 string) (*Keys, error) {
	master, err := base64.StdEncoding.DecodeString(masterB64)
	if err != nil {
		return nil, fmt.Errorf("decode master: %w", err)
	}
	if len(master) < minMasterLen {
		return nil, errors.New("master key shorter than 32 bytes")
	}
	return &Keys{master: master}, nil
}

// Derive 用 HKDF-SHA256 从主密钥派生 n 字节。
func (k *Keys) Derive(info string, n int) []byte {
	r := hkdf.New(sha256.New, k.master, nil, []byte(info))
	out := make([]byte, n)
	if _, err := r.Read(out); err != nil {
		panic("hkdf read: " + err.Error())
	}
	return out
}

// HMAC 用派生密钥对 data 做 HMAC-SHA256。
func (k *Keys) HMAC(info string, data []byte) []byte {
	key := k.Derive(info, 32)
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// Sealer 返回用于信封加密的封存器（keyID=1）。
func (k *Keys) Sealer() (*Sealer, error) {
	key := k.Derive(InfoSeal, 32)
	return NewSealer(key, 1)
}
