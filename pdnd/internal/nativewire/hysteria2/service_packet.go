package hysteria2

import (
	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/auth"
	"github.com/sagernet/sing/common/canceler"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
)

func (s *serverSession[U]) loopMessages() {
	for {
		message, err := s.quicConn.ReceiveDatagram(s.ctx)
		if err != nil {
			s.closeWithError(E.Cause(err, "receive message"))
			return
		}
		var hErr error
		if s.fecDec != nil {
			// HY3 fec：先去掉 FEC 头、必要时恢复丢的包，再逐个当 HY2 消息处理（Pandora 改动）。
			if fErr := s.fecDec.Feed(message, func(p []byte) {
				if hErr == nil {
					hErr = s.handleMessage(p)
				}
			}); fErr != nil {
				hErr = fErr
			}
		} else {
			hErr = s.handleMessage(message)
		}
		if hErr != nil {
			s.closeWithError(E.Cause(hErr, "handle message"))
			return
		}
	}
}

func (s *serverSession[U]) handleMessage(data []byte) error {
	message := allocMessage()
	// loopMessages 是本连接唯一的收包 goroutine，目标缓存不用加锁。
	err := decodeUDPMessage(message, data, &s.destCache)
	if err != nil {
		message.release()
		return E.Cause(err, "decode UDP message")
	}
	s.handleUDPMessage(message)
	return nil
}

// udpLink 是这条连接上新建 UDP 会话的下行出口：在会话组里就是组，否则是本连接。
func (s *serverSession[U]) udpLink() datagramLink {
	if s.mp != nil {
		return s.mp
	}
	return s.link
}

func (s *serverSession[U]) handleUDPMessage(message *udpMessage) {
	table := s.udp
	if s.mp != nil {
		s.mp.touch(s)
	}
	table.access.RLock()
	udpConn, loaded := table.conns[message.sessionID]
	table.access.RUnlock()
	if !loaded || common.Done(udpConn.ctx) {
		// 关闭回调只认建会话这一刻的 sessionID 和这条 conn（Pandora 改动）：message 来自
		// 对象池，转发读完就归还清零、可能已被别的包复用，回调里再读 message.sessionID
		// 是数据竞争，会删掉别的会话（常见是 0 号）的登记；同号会话已被新 conn 替换时，
		// 旧 conn 关闭也不能把新的删掉。
		sessionID := message.sessionID
		var created *udpPacketConn
		created = newUDPPacketConn(auth.ContextWithUser(s.ctx, s.authUser), s.quicConn, s.udpLink(), func() {
			table.access.Lock()
			if table.conns[sessionID] == created {
				delete(table.conns, sessionID)
			}
			table.access.Unlock()
		}, s.udpQueueSize)
		udpConn = created
		udpConn.sessionID = sessionID
		if s.mp != nil && s.mp.redundant {
			udpConn.dup = new(hy3wire.DupFilter)
		}
		table.access.Lock()
		if table.closed {
			// 连接已断、closeAll 已拷走会话列表（Pandora 改动）：此后建的会话没人会关，
			// 要等 udpTimeout。同一把锁里看到标记就不插入，这一包直接丢。
			table.access.Unlock()
			_ = created.Close()
			message.releaseMessage()
			return
		}
		if existing := table.conns[sessionID]; existing != nil && !common.Done(existing.ctx) {
			// 会话组里另一条成员连接刚建好同号会话（两条连接的收包 goroutine 并发）：用它的。
			table.access.Unlock()
			_ = created.Close()
			udpConn = existing
		} else {
			table.conns[sessionID] = udpConn
			table.access.Unlock()
			newCtx, newConn := canceler.NewPacketConn(udpConn.ctx, udpConn, s.udpTimeout)
			go s.handler.NewPacketConnectionEx(newCtx, newConn, M.SocksaddrFromNet(s.quicConn.RemoteAddr()).Unwrap(), M.ParseSocksaddr(message.destination).Unwrap(), nil)
		}
	}
	if udpConn.dup != nil && udpConn.dup.Seen(message.packetID, message.fragmentID) {
		message.releaseMessage()
		return
	}
	udpConn.inputPacket(message)
}
