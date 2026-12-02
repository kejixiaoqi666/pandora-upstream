package panel

import nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

// 留证类上报（访问留证、审计命中）的发送：各自一份在途、等面板回执，重发与去重在 node 包里。

// SendAccessReport 发访问留证的一份上报（若干个已封存窗口）。
func (s *Session) SendAccessReport(m *nodev1.AccessReport) bool {
	return s.send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_AccessReport{AccessReport: m}})
}

// SendAuditReport 发一份审计命中上报（批 1e）。
func (s *Session) SendAuditReport(m *nodev1.AuditReport) bool {
	return s.send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_AuditReport{AuditReport: m}})
}
