package panel

import nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

// SendAccessReport 发访问留证的一份上报（若干个已封存窗口）。
func (s *Session) SendAccessReport(m *nodev1.AccessReport) bool {
	return s.send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_AccessReport{AccessReport: m}})
}

// SendAuditReport 发一份审计命中上报（audit_v1）。
func (s *Session) SendAuditReport(m *nodev1.AuditReport) bool {
	return s.send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_AuditReport{AuditReport: m}})
}
