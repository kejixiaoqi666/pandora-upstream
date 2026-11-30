package service

// 按对端网段的 TCP 重传统计：入账（心跳带来的小时汇总）与读取（服务器详情「网络」卡）。
// 只存网段（IPv4 /16、IPv6 /32），不存完整地址与用户身份；保留 PeerLossRetention。

import (
	"context"
	"math"
	"net/netip"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// PeerLossRetention 是小时汇总的保留期，与机器指标的原始保留口径一致（48 小时）。
	PeerLossRetention = 48 * time.Hour
	// maxPeerLossRows 是一拍心跳最多收的网段数（节点端最多发 10 个加 1 条其余合计）。
	maxPeerLossRows = 11
	// peerLossTopN 是读取时单列的网段数。
	peerLossTopN = 5
)

// PeerLoss 是心跳里一个对端网段在一个节拍内的发送与重传增量；Prefix 为空表示其余网段合计。
type PeerLoss struct {
	Prefix                                        string
	Conns                                         uint32
	SegsOut, SegsRetrans, BytesSent, BytesRetrans uint64
}

// validPeerPrefix 只认 IPv4 /16 与 IPv6 /32 的网络地址（节点端自己归好的），空串是「其余合计」。
func validPeerPrefix(s string) bool {
	if s == "" {
		return true
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p != p.Masked() {
		return false
	}
	return (p.Addr().Is4() && p.Bits() == 16) || (p.Addr().Is6() && !p.Addr().Is4In6() && p.Bits() == 32)
}

// peerLossRows 把心跳带的网段增量规整成入库行：丢掉格式不对的与超出条数的，数值封顶到 int64，同一网段合并。
func peerLossRows(in []PeerLoss) []repo.PeerLossAdd {
	if len(in) > maxPeerLossRows {
		in = in[:maxPeerLossRows]
	}
	idx := make(map[string]int, len(in))
	out := make([]repo.PeerLossAdd, 0, len(in))
	for _, p := range in {
		if !validPeerPrefix(p.Prefix) {
			continue
		}
		add := repo.PeerLossAdd{
			Prefix: p.Prefix, Conns: clampU32(p.Conns),
			SegsOut: clampU64(p.SegsOut), SegsRetrans: clampU64(p.SegsRetrans),
			BytesSent: clampU64(p.BytesSent), BytesRetrans: clampU64(p.BytesRetrans),
		}
		if i, ok := idx[p.Prefix]; ok {
			o := &out[i]
			o.Conns = max(o.Conns, add.Conns)
			o.SegsOut, o.SegsRetrans = satAdd(o.SegsOut, add.SegsOut), satAdd(o.SegsRetrans, add.SegsRetrans)
			o.BytesSent, o.BytesRetrans = satAdd(o.BytesSent, add.BytesSent), satAdd(o.BytesRetrans, add.BytesRetrans)
			continue
		}
		idx[p.Prefix] = len(out)
		out = append(out, add)
	}
	return out
}

func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// PeerLossPeer 是一个对端网段在窗口内的合计与重传率（千分比，一位小数）。
type PeerLossPeer struct {
	Prefix                                        string
	Conns                                         int
	SegsOut, SegsRetrans, BytesSent, BytesRetrans int64
	RetransPermille                               float64
	// ShareOfRetransPermille 是该网段的重传段数占整机重传的千分比。
	ShareOfRetransPermille float64
}

// PeerLossReport 是一台服务器窗口内的网段重传概览。
type PeerLossReport struct {
	WindowHours int
	// Total 是整机合计（含其余网段）。
	TotalSegsOut, TotalSegsRetrans int64
	TotalRetransPermille           float64
	// Peers 是重传最多的前 peerLossTopN 个网段，按重传段数降序。
	Peers []PeerLossPeer
	// RestRetransPermille 是去掉这些网段后其余部分的重传率；其余没有发送量时为 nil。
	RestRetransPermille *float64
}

func permille(retrans, out int64) float64 {
	if out <= 0 {
		return 0
	}
	return math.Round(float64(retrans)*10000/float64(out)) / 10
}

// buildPeerLossReport 把按网段的合计换算成概览（纯函数）。
func buildPeerLossReport(hours int, sums []repo.PeerLossSum) PeerLossReport {
	rep := PeerLossReport{WindowHours: hours, Peers: []PeerLossPeer{}}
	named := make([]repo.PeerLossSum, 0, len(sums))
	for _, s := range sums {
		rep.TotalSegsOut = satAdd(rep.TotalSegsOut, s.SegsOut)
		rep.TotalSegsRetrans = satAdd(rep.TotalSegsRetrans, s.SegsRetrans)
		if s.Prefix != "" && s.SegsRetrans > 0 {
			named = append(named, s)
		}
	}
	rep.TotalRetransPermille = permille(rep.TotalSegsRetrans, rep.TotalSegsOut)
	sort.Slice(named, func(i, j int) bool {
		if named[i].SegsRetrans != named[j].SegsRetrans {
			return named[i].SegsRetrans > named[j].SegsRetrans
		}
		return named[i].Prefix < named[j].Prefix
	})
	if len(named) > peerLossTopN {
		named = named[:peerLossTopN]
	}
	var topOut, topRetr int64
	for _, s := range named {
		topOut, topRetr = satAdd(topOut, s.SegsOut), satAdd(topRetr, s.SegsRetrans)
		p := PeerLossPeer{
			Prefix: s.Prefix, Conns: int(s.ConnsMax),
			SegsOut: s.SegsOut, SegsRetrans: s.SegsRetrans, BytesSent: s.BytesSent, BytesRetrans: s.BytesRetrans,
			RetransPermille: permille(s.SegsRetrans, s.SegsOut),
		}
		if rep.TotalSegsRetrans > 0 {
			p.ShareOfRetransPermille = permille(s.SegsRetrans, rep.TotalSegsRetrans) // 复用千分比换算：份额 = 重传 / 整机重传
		}
		rep.Peers = append(rep.Peers, p)
	}
	if restOut := rep.TotalSegsOut - topOut; restOut > 0 {
		v := permille(rep.TotalSegsRetrans-topRetr, restOut)
		rep.RestRetransPermille = &v
	}
	return rep
}

// ServerPeerLoss 读一台服务器最近 hours 小时（1..48，越界按 1）按网段的重传概览。服务器不存在回 errs.NotFound。
func (s *Service) ServerPeerLoss(ctx context.Context, serverID uuid.UUID, hours int) (PeerLossReport, error) {
	if hours < 1 || hours > int(PeerLossRetention/time.Hour) {
		hours = 1
	}
	if _, found, err := s.repo.ServerByID(ctx, serverID, false); err != nil {
		return PeerLossReport{}, err
	} else if !found {
		return PeerLossReport{}, errs.New(errs.NotFound)
	}
	sums, err := s.repo.PeerLossSince(ctx, serverID, s.now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		return PeerLossReport{}, err
	}
	return buildPeerLossReport(hours, sums), nil
}
