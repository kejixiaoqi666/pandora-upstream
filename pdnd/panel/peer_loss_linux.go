//go:build linux

package panel

import (
	"net/netip"
	"syscall"

	"github.com/vishvananda/netlink"
)

const tcpEstablished = 1

// collectPeerSamples 经 netlink INET_DIAG 读本机所有已建立 TCP 连接的发送与重传计数（不需要 root）。
func collectPeerSamples() ([]connSample, error) {
	var out []connSample
	for _, fam := range []uint8{syscall.AF_INET, syscall.AF_INET6} {
		resp, err := netlink.SocketDiagTCPInfo(fam)
		if err != nil {
			return nil, err
		}
		for _, r := range resp {
			if r.InetDiagMsg == nil || r.TCPInfo == nil || r.InetDiagMsg.State != tcpEstablished {
				continue
			}
			addr, ok := netip.AddrFromSlice(r.InetDiagMsg.ID.Destination)
			if !ok {
				continue
			}
			ck := r.InetDiagMsg.ID.Cookie
			out = append(out, connSample{
				Key:    uint64(ck[0]) | uint64(ck[1])<<32,
				Prefix: peerPrefix(addr),
				C: connCounters{
					SegsOut:      r.TCPInfo.Segs_out,
					Retrans:      r.TCPInfo.Total_retrans,
					BytesSent:    r.TCPInfo.Bytes_sent,
					BytesRetrans: r.TCPInfo.Bytes_retrans,
				},
			})
		}
	}
	return out, nil
}
