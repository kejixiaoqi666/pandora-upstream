package render

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
)

// 入口链式组：同一个入口节点、同一个端口下挂多个落地，订阅里一个落地一条线路。
// 每条线路的凭据由（用户代理 UUID、组 ID、成员编号）派生，入口节点端认到哪份凭据就知道要走哪个落地。
// 节点端（pdnd）有同一份算法，两边各有一张相同的向量表（chain_test.go 与 pdnd 的 chaincred_test.go），改一边改另一边。

// ChainCredential 派生成员线路的凭据，形状是标准 UUID 字符串（VLESS 直接当 UUID 用，Mieru、AnyTLS 当账号名与口令用）：
// HMAC-SHA256(key = 小写用户 UUID, msg = "pandora-chain-v1" 0x00 组 ID 0x00 十进制编号) 取前 16 字节，
// 写入版本 8 与 RFC 4122 变体位。用户 UUID 是密钥，所以别人算不出一个用户的成员凭据，也反推不出用户 UUID。
func ChainCredential(userUUID, groupID string, code int) string {
	mac := hmac.New(sha256.New, []byte(strings.ToLower(strings.TrimSpace(userUUID))))
	mac.Write([]byte("pandora-chain-v1\x00" + strings.ToLower(strings.TrimSpace(groupID)) + "\x00" + strconv.Itoa(code)))
	sum := mac.Sum(nil)
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x80
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// takeCredential 返回这条线路要用的凭据：成员线路（ChainCode > 0）用派生的，其余线路原样用用户 UUID。
// 取走后把 ChainCode 清零：n 是各 nodeToXxx 的值参数，清的是副本，嵌套调用（如 Stash 调 Clash）再取时不会派生第二次。
func (n *Node) takeCredential(uuid string) string {
	if n.ChainCode <= 0 {
		return uuid
	}
	out := ChainCredential(uuid, n.ChainGroup, n.ChainCode)
	n.ChainCode = 0
	return out
}
