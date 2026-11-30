package hy3wire

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// MASQUE（RFC 9298 Proxying UDP in HTTP）的请求判定与目标解析，HY3 masque 模式用。
// 握手是 HTTP/3 扩展 CONNECT：
//
//	:method = CONNECT
//	:protocol = connect-udp
//	:path = /.well-known/masque/udp/{target_host}/{target_port}/
//
// UDP 载荷走 HTTP Datagram（RFC 9297）：Context ID（varint，0 表示 UDP 载荷）‖ 载荷。

const (
	// ConnectUDPProtocol 是 CONNECT-UDP 扩展 CONNECT 的 :protocol 值。
	ConnectUDPProtocol = "connect-udp"
	// MasquePathPrefix 是 RFC 9298 缺省 URI 模板的路径前缀。
	MasquePathPrefix = "/.well-known/masque/udp/"
)

var ErrNotMASQUE = errors.New("masque: not a valid CONNECT-UDP request")

// MASQUETarget 是从 URI 模板解析出的目标。Host 不带 IPv6 的方括号。
type MASQUETarget struct {
	Host string
	Port uint16
}

// IsMASQUERequest 判断是否为 CONNECT-UDP 请求：必须是扩展 CONNECT 且 :protocol 为
// connect-udp（quic-go 的 http3 把 :protocol 放进 Request.Proto）。只看路径前缀不算。
func IsMASQUERequest(req *http.Request) bool {
	return req != nil && req.Method == http.MethodConnect && req.Proto == ConnectUDPProtocol
}

// ParseMASQUETarget 从未解码的请求路径（URL.EscapedPath）取目标。各段单独解码，
// 主机里编码的「/」不会被当成分段。
func ParseMASQUETarget(escapedPath string) (MASQUETarget, error) {
	rest, ok := strings.CutPrefix(escapedPath, MasquePathPrefix)
	if !ok {
		return MASQUETarget{}, fmt.Errorf("%w: path %q", ErrNotMASQUE, escapedPath)
	}
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	if len(parts) != 2 {
		return MASQUETarget{}, fmt.Errorf("%w: path %q needs host and port", ErrNotMASQUE, escapedPath)
	}
	host, err := url.PathUnescape(parts[0])
	if err != nil {
		return MASQUETarget{}, fmt.Errorf("%w: host: %v", ErrNotMASQUE, err)
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return MASQUETarget{}, fmt.Errorf("%w: empty host", ErrNotMASQUE)
	}
	port, err := strconv.ParseUint(parts[1], 10, 16)
	if err != nil || port == 0 {
		return MASQUETarget{}, fmt.Errorf("%w: invalid port %q", ErrNotMASQUE, parts[1])
	}
	return MASQUETarget{Host: host, Port: uint16(port)}, nil
}
