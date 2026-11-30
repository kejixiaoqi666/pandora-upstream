package kernel

import (
	M "github.com/sagernet/sing/common/metadata"
	"net"
	"net/netip"
)

func remoteIP(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

type vlessDestination struct {
	Command byte
	Host    string
	Domain  string
	IP      netip.Addr
	Port    uint16
	// Flow 来自请求头里的 addons。空表示不启用流控。
	Flow string
	// Vision 表示这条连接后续要按 XTLS Vision 的帧格式收发。
	Vision bool
	// RawUUID 是握手里那 16 个原始字节。Vision 的首帧前缀要跟它逐字节
	// 比对，从字符串再解析回去只是徒增一处可能失败的转换。
	RawUUID [16]byte
}

var vmessAddressSerializer = M.NewSerializer(
	M.AddressFamilyByte(0x01, M.AddressFamilyIPv4),
	M.AddressFamilyByte(0x03, M.AddressFamilyIPv6),
	M.AddressFamilyByte(0x02, M.AddressFamilyFqdn),
	M.PortThenAddress(),
)
