package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/order/service"
)

// originHeaderMax 是每个来源请求头最多取多少字节：只用来认客户端与域名，超长的截掉不影响归类。
const originHeaderMax = 512

// requestOrigin 从建单请求里取来源线索（UA、Origin、Referer），原样交给 service 归类成订单的下单来源；handler 不读设置、不做判断。
func requestOrigin(c *gin.Context) service.RequestOrigin {
	return service.RequestOrigin{
		UserAgent: clipHeader(c.GetHeader("User-Agent")),
		Origin:    clipHeader(c.GetHeader("Origin")),
		Referer:   clipHeader(c.GetHeader("Referer")),
	}
}

func clipHeader(v string) string {
	if len(v) > originHeaderMax {
		return v[:originHeaderMax]
	}
	return v
}
