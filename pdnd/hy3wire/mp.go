package hy3wire

import "sync"

// 多路径（能力名 mp）：几条 QUIC 连接合成一个会话组，代理 UDP 的会话归组所有。
//
//   - 第一条连接认证时带 mp 能力，服务端在响应里回 HeaderSession（组令牌）；
//   - 客户端经另一条路径（另一张网卡、另一个端口）再连一次，认证请求带 HeaderJoin
//     = 组令牌，口令必须与组的主人相同，服务端把它并进组（同一组至多 MPMaxMembers 条）；
//   - 组内任一条连接断了，UDP 会话不断，下行改走别的成员；全断了才收尾；
//   - 请求头 HeaderMP = MPRedundant 时，下行在每个成员上各发一份，上行客户端也可以
//     各发一份，收端按（会话号、包号、分片号）去重（DupFilter）。缺省只走最近有上行的
//     那条（失效切换）。
//
// TCP 代理流仍然在各自的连接上，连接断了流就断（QUIC 流不能跨连接迁移）。
const (
	HeaderSession = "Hysteria-Session"
	HeaderJoin    = "Hysteria-Join"
	HeaderMP      = "Hysteria-MP"
	MPRedundant   = "redundant"
	MPMaxMembers  = 4
)

// dupSlots 是去重窗口的槽数：冗余发送的两份前后到达只差几十毫秒，这个窗口足够；
// 每个 UDP 会话 1KB，只在冗余模式下才分配。
const dupSlots = 256

// DupFilter 认出重复到达的 UDP 消息，可并发使用。零值可用。
type DupFilter struct {
	mu    sync.Mutex
	slots [dupSlots]uint32
}

// Seen 记下（包号、分片号），之前见过返回 true。槽位冲突时旧记录被挤掉，只会让
// 极少数重复包漏过去（多交一次），不会误丢新包。
func (f *DupFilter) Seen(packetID uint16, fragID uint8) bool {
	key := (uint32(packetID)<<8 | uint32(fragID)) + 1
	idx := (uint32(packetID)*7 + uint32(fragID)) % dupSlots
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.slots[idx] == key {
		return true
	}
	f.slots[idx] = key
	return false
}
