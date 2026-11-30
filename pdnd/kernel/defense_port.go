package kernel

import (
	"net"
	"net/netip"
)

// 源端口规律摘要（DEF-308，docs/node-defense/DESIGN.md 第 4 节）。
//
// 节点只数「相邻两次失败连接的源端口」是同一个、还是只大了一点点，面板拿这三个数去评分。
// 为什么只记比较结果而不记端口本身：摘要是每桶固定几个计数，不随连接数增长（I8），也不会把端口序列当成指纹外传（I9）。
// 采样的是失败连接的对端端口：握手没完成的 SYN 扫描到不了这里（那由 P5 的 nft 路径看），
// 能到这里的是走完 TCP 三次握手的探测，它们的源端口来自系统自动分配或工具自己绑定。

// portSeqMaxStep 是「顺序递增」允许的最大步长：系统自动分配的源端口常常一次加 1 或 2，
// 中间被同机别的连接占用时会更大一点。
const portSeqMaxStep = 4

// portTrack 是一个桶里的端口比较累计；零值可直接用。
type portTrack struct {
	last  uint16
	pairs uint32
	same  uint32
	seq   uint32
}

// observe 记一次连接的源端口。端口 0 表示没有端口，不采样，也不打断上一个端口的比较链。
func (p *portTrack) observe(port uint16) {
	if port == 0 {
		return
	}
	if p.last != 0 && p.pairs < ^uint32(0) {
		p.pairs++
		switch d := int(port) - int(p.last); {
		case d == 0:
			p.same++
		case d >= 1 && d <= portSeqMaxStep:
			p.seq++
		}
	}
	p.last = port
}

// addrPort 取对端的源端口；不是 TCP 地址（UDP 来源可伪造、管道没有端口）返回 0。
func addrPort(addr net.Addr) uint16 {
	switch a := addr.(type) {
	case nil:
		return 0
	case *net.TCPAddr:
		return clampPort(a.Port)
	case *net.UDPAddr:
		return 0
	default:
		ap, _ := netip.ParseAddrPort(addr.String()) // 解析失败得到零值，端口是 0
		return ap.Port()
	}
}

func clampPort(p int) uint16 {
	if p < 1 || p > 65535 {
		return 0
	}
	return uint16(p)
}
