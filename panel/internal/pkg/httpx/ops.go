package httpx

import (
	"crypto/sha256"
	"crypto/subtle"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// OpsHeader 是运维请求带令牌的请求头。我们自己的脚本（测试拉取、探测、验收）带它，用户伪造不了令牌。
const OpsHeader = "X-Pandora-Ops"

// OpsMark 认运维请求：头里的令牌与配置的运维令牌相同（先各取 sha256 再常量时间比较，长度也不泄露）时
// 给 ctx 里的来源信息打上 Ops 标记。不论对错都把这个头删掉，不往下游传；没配令牌时一律不认。
// 带错或不带的请求照普通用户处理，不回任何提示。要排在 RequestID 之后（它放进 reqmeta）。
func OpsMark(token string) gin.HandlerFunc {
	var want [sha256.Size]byte
	if token != "" {
		want = sha256.Sum256([]byte(token))
	}
	return func(c *gin.Context) {
		got := c.Request.Header.Get(OpsHeader)
		if got == "" {
			c.Next()
			return
		}
		c.Request.Header.Del(OpsHeader)
		if token != "" {
			h := sha256.Sum256([]byte(got))
			if subtle.ConstantTimeCompare(h[:], want[:]) == 1 {
				ctx := c.Request.Context()
				m := reqmeta.From(ctx)
				m.Ops = true
				c.Request = c.Request.WithContext(reqmeta.With(ctx, m))
			}
		}
		c.Next()
	}
}
