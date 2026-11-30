package service

import (
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 事件列表只留「值得一看」的记录：同一来源、同一令牌、同一原因与结果的重复命中（客户端定时重试、扫描器连发）一分钟内只落一条事件，
// 其余只进计数（总览里的次数照常增加，不丢）。不然一个每秒拉一次的客户端一小时就是 3600 行，把真正不同的事件淹掉。
const (
	eventDedupWindow = time.Minute
	eventDedupMax    = 20000 // 表满了整体清空，内存有上限
)

type eventKey struct {
	scope, verdict, reason, ip, token string
}

// enqueueEvent 把事件放进写库队列；一分钟内同类重复会合并，保留第一条事件的请求关联键，队列满了直接丢（计数已经在调用方记过）。
func (s *Service) enqueueEvent(e model.Event) {
	k := eventKey{e.Scope, e.Verdict, e.Reason, e.IP, e.TokenHash}
	now := e.At
	s.mu.Lock()
	if last, ok := s.evSeen[k]; ok && now.Sub(last) < eventDedupWindow {
		s.mu.Unlock()
		return
	}
	if len(s.evSeen) >= eventDedupMax {
		s.evSeen = map[eventKey]time.Time{}
	}
	s.evSeen[k] = now
	s.mu.Unlock()
	select {
	case s.events <- e:
	default:
	}
}
