package core

// AuditHit 是一个入站上某账号命中某审计编号的次数（audit_v1，见 kernel/audit_hits.go）。
type AuditHit struct {
	UserID  int64
	AuditID int64
	Hits    uint64
}

// AuditSource 是内核的可选能力：取出并清零某入站的审计命中计数。没实现的内核不计审计。
type AuditSource interface {
	TakeAuditHits(tag string) []AuditHit
}

var _ AuditSource = (*ScopedCore)(nil)

// TakeAuditHits 按本面板的 tag 前缀转给内层内核；内层不支持时返回 nil。
func (s *ScopedCore) TakeAuditHits(tag string) []AuditHit {
	src, ok := s.inner.(AuditSource)
	if !ok {
		return nil
	}
	return src.TakeAuditHits(s.scoped(tag))
}
