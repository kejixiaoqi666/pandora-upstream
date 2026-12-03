package panel

import (
	"net/netip"
	"sort"
	"sync"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// 对端网段的 TCP 重传统计（心跳 HostMetrics.peer_loss）：入口机整体重传率会被个别线路拉高，
// 按对端网段聚合后才能分清是机器问题还是个别用户的线路。只带网段（IPv4 /16、IPv6 /32），不带完整地址与用户身份。

// peerLossTop 是每个节拍最多单列的网段数，其余并入 prefix 为空的一条。
const peerLossTop = 10

// connCounters 是一条连接在内核里的累计计数（tcp_info）。
type connCounters struct {
	SegsOut, Retrans        uint32
	BytesSent, BytesRetrans uint64
}

// connSample 是一次采样里的一条已建立连接。Key 是内核给的套接字唯一值（cookie）。
type connSample struct {
	Key    uint64
	Prefix string
	C      connCounters
}

// peerPrefix 把对端地址归到网段：IPv4（含 IPv4 映射的 IPv6）取 /16，IPv6 取 /32。回环与未指定地址返回空串。
func peerPrefix(a netip.Addr) string {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsUnspecified() {
		return ""
	}
	bits := 16
	if a.Is6() {
		bits = 32
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

// peerLossTracker 把每次采样的累计计数换算成本节拍的增量并按网段聚合。
// 第一次采样只记基线（刚启动时已有连接的历史累计不算这一节拍的）；连接关闭后它尾部的增量丢掉，量很小。
type peerLossTracker struct {
	mu   sync.Mutex
	prev map[uint64]connCounters
}

// Update 吃一次采样，返回按重传段数降序的前 peerLossTop 个有重传的网段，其余合并成 prefix 为空的一条。
// 没有任何增量时返回 nil。
func (t *peerLossTracker) Update(samples []connSample) []*nodev1.PeerLoss {
	t.mu.Lock()
	defer t.mu.Unlock()
	first := t.prev == nil
	next := make(map[uint64]connCounters, len(samples))
	agg := make(map[string]*nodev1.PeerLoss)
	for _, s := range samples {
		next[s.Key] = s.C
		if first || s.Prefix == "" {
			continue
		}
		d := s.C
		if p, ok := t.prev[s.Key]; ok {
			d = connCounters{
				SegsOut:      s.C.SegsOut - p.SegsOut,
				Retrans:      s.C.Retrans - p.Retrans,
				BytesSent:    sub64(s.C.BytesSent, p.BytesSent),
				BytesRetrans: sub64(s.C.BytesRetrans, p.BytesRetrans),
			}
		}
		e := agg[s.Prefix]
		if e == nil {
			e = &nodev1.PeerLoss{Prefix: s.Prefix}
			agg[s.Prefix] = e
		}
		e.Conns++
		e.SegsOut += uint64(d.SegsOut)
		e.SegsRetrans += uint64(d.Retrans)
		e.BytesSent += d.BytesSent
		e.BytesRetrans += d.BytesRetrans
	}
	t.prev = next
	return topPeerLoss(agg)
}

func sub64(cur, prev uint64) uint64 {
	if cur < prev {
		return cur // 计数回绕或套接字被复用，按新连接算
	}
	return cur - prev
}

func topPeerLoss(agg map[string]*nodev1.PeerLoss) []*nodev1.PeerLoss {
	all := make([]*nodev1.PeerLoss, 0, len(agg))
	for _, e := range agg {
		all = append(all, e)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].SegsRetrans != all[j].SegsRetrans {
			return all[i].SegsRetrans > all[j].SegsRetrans
		}
		return all[i].Prefix < all[j].Prefix
	})
	var out []*nodev1.PeerLoss
	other := &nodev1.PeerLoss{}
	for _, e := range all {
		if len(out) < peerLossTop && e.SegsRetrans > 0 {
			out = append(out, e)
			continue
		}
		other.Conns += e.Conns
		other.SegsOut += e.SegsOut
		other.SegsRetrans += e.SegsRetrans
		other.BytesSent += e.BytesSent
		other.BytesRetrans += e.BytesRetrans
	}
	if other.Conns > 0 || other.SegsOut > 0 {
		out = append(out, other)
	}
	return out
}
