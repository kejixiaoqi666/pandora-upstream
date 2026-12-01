package service

import "time"

// SessionDiagnostics 是当前在线会话的匿名聚合：代次仅为面板计算序号，不表示节点已应用。
type SessionDiagnostics struct {
	Sessions            int
	Features            map[string]int
	Transports          map[string]int
	ConfigSeq, UsersSeq uint64
	PendingUsers        int
	OldestUsersWait     time.Duration
	LastUsersAck        time.Duration
	LastUsersAckAt      time.Time
	LastTrafficAt       time.Time
}

// Diagnostics 不暴露服务器、实例、订阅或节点标识；逐会话锁，不持 manager 锁读会话。
func (m *Sessions) Diagnostics() SessionDiagnostics {
	out := SessionDiagnostics{Features: map[string]int{}, Transports: map[string]int{}}
	m.mu.Lock()
	ss := []*Session{}
	for _, inst := range m.byServer {
		for _, s := range inst {
			ss = append(ss, s)
		}
	}
	m.mu.Unlock()
	now := m.now()
	for _, s := range ss {
		s.mu.Lock()
		if s.err != nil || s.termErr != nil {
			s.mu.Unlock()
			continue
		}
		out.Sessions++
		out.Transports[s.transport]++
		for _, f := range s.features {
			out.Features[f]++
		}
		if s.cfgSeq > out.ConfigSeq {
			out.ConfigSeq = s.cfgSeq
		}
		if s.usersSeq > out.UsersSeq {
			out.UsersSeq = s.usersSeq
		}
		for id, st := range s.nodes {
			// 不在配置里的节点（能力门跳过等）没有入站，等不到回执，不算在等
			if _, ok := s.cfgWant[id]; !ok {
				continue
			}
			if st.latest != nil && !st.sentAt.IsZero() && st.sent != nil && st.confirmed != st.sent.Version {
				out.PendingUsers++
				if d := now.Sub(st.sentAt); d > out.OldestUsersWait {
					out.OldestUsersWait = d
				}
			}
		}
		if s.lastUsersAckAt.After(out.LastUsersAckAt) {
			out.LastUsersAckAt, out.LastUsersAck = s.lastUsersAckAt, s.lastUsersAck
		}
		if s.lastTrafficAt.After(out.LastTrafficAt) {
			out.LastTrafficAt = s.lastTrafficAt
		}
		s.mu.Unlock()
	}
	return out
}
