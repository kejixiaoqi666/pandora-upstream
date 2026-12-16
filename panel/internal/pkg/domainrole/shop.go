package domainrole

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

// Shop 只由网关在核对域名绑定后写入。导入页和兑换页同源，App 始终使用平台链接。
type Shop struct {
	Owner     uuid.UUID
	Challenge uuid.UUID
	Host      string
	Sealer    *crypto.Sealer
}

const shopKey = "domainrole.shop"

func (s Shop) Set(c *gin.Context) { c.Set(shopKey, s) }

func CurrentShop(c *gin.Context) (Shop, bool) {
	value, ok := c.Get(shopKey)
	if !ok {
		return Shop{}, false
	}
	return value.(Shop), true
}

// 每次兑换使用不同的 cookie，防止同一浏览器里两张卡的结果互相覆盖。
// 查询串只是选择器；平台链接只出现在封存的 cookie 和发给买家的响应里。
func (s Shop) aad(id string) []byte {
	return []byte("shop-import:" + s.Owner.String() + ":" + s.Challenge.String() + ":" + s.Host + ":" + id)
}

func (s Shop) IssueImport(c *gin.Context, link string) (string, error) {
	id := uuid.NewString()
	const ttl = 10 * time.Minute
	payload := strconv.FormatInt(time.Now().Add(ttl).Unix(), 10) + "\n" + link
	sealed, err := s.Sealer.Seal([]byte(payload), s.aad(id))
	if err != nil {
		return "", err
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: "__Host-import-" + id, Value: base64.RawURLEncoding.EncodeToString(sealed), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(ttl.Seconds())})
	return "/import?t=" + id, nil
}

func (s Shop) ImportLink(c *gin.Context) string {
	id := c.Query("t")
	if uuid.Validate(id) != nil {
		return ""
	}
	cookie, err := c.Request.Cookie("__Host-import-" + id)
	if err != nil {
		return ""
	}
	sealed, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return ""
	}
	payload, err := s.Sealer.Open(sealed, s.aad(id))
	if err != nil {
		return ""
	}
	expires, link, _ := strings.Cut(string(payload), "\n")
	until, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || until <= time.Now().Unix() {
		return ""
	}
	return link
}
