package app

// 本机运维套接字（http.ops.socket）：serve 在一个 unix 套接字上另起一个引擎，只挂机群升级要的那几条路由
// （route.OpsModule），给面板机上的 pandora fleet 用。节点会话与「这台能不能升」的事实只在 serve 进程的内存里，
// 所以下发只能进这个进程；又不想把后台管理员的口令放上面板机，于是开这个不登录的本机入口。
//
// 鉴权只有一层：连得上套接字。文件 0600、属主是面板账号，所在目录由 systemd 单元给（RuntimeDirectory，0750），
// 所以只有 root 与面板账号连得上。引擎上没有 Authenticate，请求里没有主体，审计按「没有主体、没有来源地址」记成系统。

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/gin-gonic/gin"
)

// opsSocketMode 是套接字文件的权限：只有属主（面板账号）能连，root 不受它限制。
const opsSocketMode = 0o600

// newOpsEngine 建本机运维套接字上的引擎。和 newEngine 比少了运维令牌、安全响应头、并发名额与探活
// （对端是本机脚本，不是浏览器，也没有 nginx），不设 TrustedPlatform（没有 nginx 覆写 X-Real-IP，请求头里的地址不能信）；
// extra 是引擎专属的中间件。路由由 newEngines 按 route.OpsModule 挂。
func newOpsEngine(r *runtime, metricsMW gin.HandlerFunc, extra ...gin.HandlerFunc) *gin.Engine {
	e := gin.New()
	e.HandleMethodNotAllowed = true
	e.RedirectTrailingSlash = false
	if err := e.SetTrustedProxies(nil); err != nil {
		panic(err) // nil 列表不会出错
	}
	e.Use(
		httpx.RequestID(r.log),
		localOrigin,
		httpx.AccessLog(),
		metricsMW,
		httpx.Recovery(),
		httpx.Errors(),
		httpx.Timeout(r.cfg.HTTP.Admin.RequestTimeout, nil),
	)
	e.Use(extra...)
	e.NoRoute(httpx.NoRoute)
	e.NoMethod(httpx.NoMethod)
	return e
}

// localOrigin 把来源地址清空：对端是本机进程，没有客户端 IP。不靠 gin 对 unix 套接字的对端地址怎么解析，这里写死。
// 要排在 RequestID 之后（它放进 reqmeta）。审计的 fillActor 据此把这些请求记成系统，而不是匿名访客。
func localOrigin(c *gin.Context) {
	ctx := c.Request.Context()
	m := reqmeta.From(ctx)
	m.IP = ""
	c.Request = c.Request.WithContext(reqmeta.With(ctx, m))
	c.Next()
}

// listenOpsSocket 在 path 上监听并把文件权限收成 opsSocketMode。
// 上一个进程被杀时会留下套接字文件，要先删才绑得上；删之前先连一下：还有进程在听就报错、什么都不动
// （否则手工再起一个 serve 会把正在服务的那个入口顶掉，自己随后撞端口退出时又把文件删了），
// 连接被拒才当成残留。只删套接字，别的文件不碰。
// 绑定到改权限之间文件权限是 0777 去掉 umask：单元里 UMask=0027，这一瞬间也没有别人可写（连接要写权限）。
func listenOpsSocket(path string) (net.Listener, error) {
	switch fi, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case fi.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("%s 已存在且不是套接字", path)
	default:
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			_ = c.Close()
			return nil, fmt.Errorf("%s 上已有进程在监听", path)
		}
		// 只有「连接被拒」才说明没人在听；别的错（如对面积压满了、连接超时）分不清，宁可起不来也不删
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("探不出 %s 上还有没有进程在监听: %w", path, err)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, opsSocketMode); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}
