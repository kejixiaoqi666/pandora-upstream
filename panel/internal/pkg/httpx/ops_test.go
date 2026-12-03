package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// opsProbe 跑一次带（或不带）运维头的请求，返回处理器看到的 Ops 标记与下游还看不看得到这个头。
func opsProbe(t *testing.T, token, header string) (ops bool, leaked bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(RequestID(zap.NewNop()), OpsMark(token))
	e.GET("/x", func(c *gin.Context) {
		ops = reqmeta.From(c.Request.Context()).Ops
		leaked = c.Request.Header.Get(OpsHeader) != ""
		NoContent(c)
	})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if header != "" {
		req.Header.Set(OpsHeader, header)
	}
	e.ServeHTTP(httptest.NewRecorder(), req)
	return ops, leaked
}

func TestOpsMark(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef-ops"
	cases := []struct {
		name, token, header string
		want                bool
	}{
		{"令牌对", tok, tok, true},
		{"令牌错", tok, tok + "x", false},
		{"同长度错一位", tok, "1" + tok[1:], false},
		{"没带头", tok, "", false},
		{"没配令牌时带什么都不认", "", tok, false},
		{"没配令牌时带空串也不认", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ops, leaked := opsProbe(t, c.token, c.header)
			if ops != c.want {
				t.Fatalf("Ops = %v，要 %v", ops, c.want)
			}
			if leaked {
				t.Fatal("运维头应在中间件里删掉，不往下游传")
			}
		})
	}
}
