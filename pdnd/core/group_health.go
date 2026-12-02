package core

// GroupMemberHealth 是一个出站组成员现在的健康（批 3b，见 kernel/outbound_group.go）。
type GroupMemberHealth struct {
	Group  string
	Member string
	Up     bool
}

// GroupHealthSource 是内核的可选能力：报某入站当前生效的出站组成员健康。没实现的内核不报。
type GroupHealthSource interface {
	GroupHealth(tag string) []GroupMemberHealth
}

var _ GroupHealthSource = (*ScopedCore)(nil)

// GroupHealth 按本面板的 tag 前缀转给内层内核；内层不支持时返回 nil。
func (s *ScopedCore) GroupHealth(tag string) []GroupMemberHealth {
	src, ok := s.inner.(GroupHealthSource)
	if !ok {
		return nil
	}
	return src.GroupHealth(s.scoped(tag))
}
