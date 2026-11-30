package node

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// realityProbeTimeout 是每一次握手（含 TCP 建连）的时限。
const realityProbeTimeout = 5 * time.Second

// dialControl 即 net.Dialer.ControlContext。
type dialControl = func(ctx context.Context, network, address string, c syscall.RawConn) error

// dest 来自面板下发的入站配置：只连公网地址（解析后检查），不让自测变成探测本机与内网端口的手段。
// 被拒的目标按连不上报 dial_failed。
func defaultRealityProbe(ctx context.Context, dest, sni string) RealityProbeResult {
	return probeRealityTarget(ctx, dest, sni, realityProbeTimeout, core.PublicDialControl)
}

// probeRealityTarget 对目标站握手两次：先同时带 X25519MLKEM768 与 X25519（主流浏览器的形状），
// 记站点选的组、TLS 版本、ALPN 与耗时；通过且是 TLS 1.3 再只带 X25519MLKEM768，看站点是否支持后量子混合组。
// 握完即关，不发应用数据。
func probeRealityTarget(ctx context.Context, dest, sni string, timeout time.Duration, control dialControl) RealityProbeResult {
	start := time.Now()
	st, code := realityHandshake(ctx, dest, sni, []tls.CurveID{tls.X25519MLKEM768, tls.X25519}, tls.VersionTLS12, timeout, control)
	if code != "" {
		return RealityProbeResult{ErrorCode: code}
	}
	res := RealityProbeResult{
		TLS13:         st.Version == tls.VersionTLS13,
		SelectedGroup: uint16(st.CurveID),
		H2:            st.NegotiatedProtocol == "h2",
		Handshake:     time.Since(start),
	}
	if !res.TLS13 {
		res.ErrorCode = realityErrNotTLS13
		return res
	}
	_, code = realityHandshake(ctx, dest, sni, []tls.CurveID{tls.X25519MLKEM768}, tls.VersionTLS13, timeout, control)
	res.HybridOnlyOK = code == ""
	return res
}

// realityHandshake 建一条 TLS 连接并返回协商结果；失败时返回原因码。
func realityHandshake(ctx context.Context, dest, sni string, curves []tls.CurveID, minVersion uint16, timeout time.Duration, control dialControl) (tls.ConnectionState, string) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d := net.Dialer{ControlContext: control}
	raw, err := d.DialContext(ctx, "tcp", dest)
	if err != nil {
		return tls.ConnectionState{}, realityErrCode(ctx, err, realityErrDialFailed)
	}
	defer func() { _ = raw.Close() }()
	conn := tls.Client(raw, &tls.Config{
		ServerName: sni,
		NextProtos: []string{"h2", "http/1.1"},
		MinVersion: minVersion,
		MaxVersion: tls.VersionTLS13,
		// 只看站点的握手参数，不判断证书：REALITY 客户端本来就不按目标站的证书校验
		InsecureSkipVerify: true,
		CurvePreferences:   curves,
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		return tls.ConnectionState{}, realityErrCode(ctx, err, realityErrTLSFailed)
	}
	return conn.ConnectionState(), ""
}

func realityErrCode(ctx context.Context, err error, fallback string) string {
	var ne net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return realityErrTimeout
	}
	return fallback
}
