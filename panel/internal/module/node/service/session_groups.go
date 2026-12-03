package service

import (
	"slices"

	"github.com/google/uuid"
)

// 出站组健康：节点心跳里每个入站带它出站组成员的上下线，面板只放在会话内存里给后台机器列表看，
// 每拍整份替换，会话结束即没有；不落库、不参与下发判断（切换在节点本机做，面板只展示）。

const (
	// maxGroupMembersPerBeat 限一拍心跳里留下的成员条数；一个组至多 16 个成员，正常远够。
	maxGroupMembersPerBeat = 512
	// maxGroupNameBytes 限组名与成员名的字节数（都是出站 tag，保存时至多 64 个字符），超长或空的条目丢掉。
	maxGroupNameBytes = 4 * maxRoutingTag
)

// OutboundGroupMember 是心跳里出站组的一个成员：Up 为假表示节点连续检查失败、正跳过它。
type OutboundGroupMember struct {
	Group  string
	Member string
	Up     bool
}

// NodeGroupMember 是某节点某出站组里一个成员的状态。
type NodeGroupMember struct {
	NodeID uuid.UUID
	OutboundGroupMember
}

// keepGroupHealth 用这一拍心跳替换会话里的组健康；只留这条会话下发了名单的节点（别的节点 id 是节点端乱报）。
func (s *Session) keepGroupHealth(nodes []NodeRuntime) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []NodeGroupMember
	for _, n := range nodes {
		if _, ok := s.nodes[n.NodeID]; !ok {
			continue
		}
		for _, g := range n.OutboundGroups {
			if len(out) >= maxGroupMembersPerBeat {
				break
			}
			if g.Group == "" || g.Member == "" || len(g.Group) > maxGroupNameBytes || len(g.Member) > maxGroupNameBytes {
				continue
			}
			out = append(out, NodeGroupMember{NodeID: n.NodeID, OutboundGroupMember: g})
		}
	}
	s.groups = out
}

// groupHealth 返回会话里最近一拍的组健康副本。
func (s *Session) groupHealth() []NodeGroupMember {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.groups)
}
