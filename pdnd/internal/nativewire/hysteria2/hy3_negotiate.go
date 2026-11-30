package hysteria2

import (
	"crypto/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	E "github.com/sagernet/sing/common/exceptions"
)

// applyHY3Options 在 NewService 里装 HY3 的服务端选项：portpool 的候选端口与密钥、
// obfs2（与 Salamander 互斥，开了就在能力位里带上 obfs2）。
func (s *Service[U]) applyHY3Options(options ServiceOptions) error {
	if options.ServerCaps.Has(hy3wire.CapPortPool) {
		if len(options.PortPool) < 2 {
			return E.New("hysteria2: hy3 portpool needs hop ports")
		}
		s.portPool = append([]uint16(nil), options.PortPool...)
		s.portPoolInterval = options.PortPoolInterval
		if s.portPoolInterval <= 0 {
			s.portPoolInterval = 30 * time.Second
		}
		s.portPoolSecret = make([]byte, 32)
		if _, err := rand.Read(s.portPoolSecret); err != nil {
			return err
		}
	}
	if options.Obfs2Password != "" {
		if options.SalamanderPassword != "" {
			return E.New("hysteria2: salamander and obfs2 are mutually exclusive")
		}
		obfs, err := newObfs2Obfs(options.Obfs2Password)
		if err != nil {
			return err
		}
		s.obfs2 = obfs
		s.serverCaps |= hy3wire.CapObfs2
	}
	return nil
}

// writeHY3Headers 在服务端声明了能力位时才写回协商结果；未配置 HY3 的节点
// 不写任何头，认证响应与 HY2 完全一致。
func writeHY3Headers(h http.Header, effective hy3wire.Capability, rx uint64, serverCaps hy3wire.Capability) {
	if serverCaps == 0 {
		return
	}
	h.Set(hy3wire.HeaderCaps, effective.String())
	if rx > 0 {
		h.Set(hy3wire.HeaderBW, strconv.FormatUint(rx, 10))
	}
}

// negotiateHY3 在认证成功、写响应头之前按生效能力位（客户端 ∩ 服务端）装好这条
// 连接的 fec / mp / portpool，并把各自的参数写进响应头（Pandora 改动，上游没有）。
// 只在认证 goroutine 里调一次，之后 loopMessages 才起，字段不用加锁。
func (s *serverSession[U]) negotiateHY3(resp, req http.Header, effective hy3wire.Capability) error {
	if effective.Has(hy3wire.CapFEC) {
		// 组大小由客户端要（它知道自己这边丢不丢包）；两个方向用同一个 k。
		k := hy3wire.ParseFECParam(req.Get(hy3wire.HeaderFEC))
		conn := s.quicConn
		s.link.fec = hy3wire.NewFECEncoder(k, conn.SendDatagram)
		s.fecDec = &hy3wire.FECDecoder{}
		resp.Set(hy3wire.HeaderFEC, hy3wire.FormatFECParam(k))
	}
	if effective.Has(hy3wire.CapPortPool) && len(s.portPool) > 0 {
		// 同一用户（口令）在同一节点进程里每次拿到同一组端口。
		key := req.Get("Hysteria-Auth")
		ports := hy3wire.PickPorts(s.portPoolSecret, key, s.portPool, hy3wire.PortPoolSize)
		resp.Set(hy3wire.HeaderPortPool, hy3wire.FormatPortPool(ports, s.portPoolInterval))
	}
	if effective.Has(hy3wire.CapMultipath) {
		redundant := strings.EqualFold(strings.TrimSpace(req.Get(hy3wire.HeaderMP)), hy3wire.MPRedundant)
		group, err := s.mpGroups.join(s, strings.TrimSpace(req.Get(hy3wire.HeaderJoin)), redundant)
		if err != nil {
			return err
		}
		s.mp = group
		s.udp = group.udp
		resp.Set(hy3wire.HeaderSession, group.token)
		if group.redundant {
			resp.Set(hy3wire.HeaderMP, hy3wire.MPRedundant)
		}
	}
	return nil
}
