package frawwire

import "time"

// markConnected 在 ICE/DTLS 建好时调用一次：放行 WaitConnected，并按当前通道数起空闲计时。
func (p *Peer) markConnected() {
	p.connectOnce.Do(func() { close(p.connected) })
	p.mu.Lock()
	p.idleCheckLocked()
	p.mu.Unlock()
}

// idleCheckLocked 在通道计数（channels、pending、opening）每次变化后调用，必须持 p.mu：
// 已建立、未关闭且计数为 0 时起回收计时，计数不为 0 就撤掉。计数与开通道在同一把锁下变化，
// 所以计时到点时复核仍为 0 才关闭，不会关掉正在打开通道的 Peer。
func (p *Peer) idleCheckLocked() {
	if p.idleTimeout <= 0 || p.closed {
		return
	}
	connected := false
	select {
	case <-p.connected:
		connected = true
	default:
	}
	if !connected || len(p.channels)+len(p.pending)+p.opening > 0 {
		p.stopIdleLocked()
		return
	}
	if p.idleTimer != nil {
		return
	}
	p.idleGen++
	gen := p.idleGen
	p.idleTimer = time.AfterFunc(p.idleTimeout, func() {
		p.mu.Lock()
		fire := p.idleGen == gen && p.idleTimer != nil && !p.closed && len(p.channels)+len(p.pending)+p.opening == 0
		p.mu.Unlock()
		if fire {
			_ = p.Close()
		}
	})
}

// stopIdleLocked 撤掉回收计时（持 p.mu）；已经到点、正在等锁的回调凭 idleGen 失效。
func (p *Peer) stopIdleLocked() {
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
		p.idleGen++
	}
}
