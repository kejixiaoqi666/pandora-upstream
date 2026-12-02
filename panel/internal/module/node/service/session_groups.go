package service

import (
	"slices"

	"github.com/google/uuid"
)

// 出站组健康（批 3b）：节点心跳里每个入站带它出站组成员的健康，面板只放在会话内存里给后台机器列表看，
// 每拍整份替换，会话结束即没有；不落库、不参与下发判断（切换在节点本机做，面板只展示）。

// maxGroupMembersPerBeat 限一拍心跳里留下的成员条数；节点一个组至多 16 个成员，正常远够。
const maxGroupMembersPerBeat = 512

// maxGroupNameBytes 限组名与成员名长度（都是出站 tag），超长的条目丢掉。
const maxGroupNameBytes = 64

// NodeGroupMember 是某节点某出站组里一个成员的状态。
type NodeGroupMember struct {
	NodeID uuid.UUID
	Group  string
	Member string
	Up     bool
}

// keepGroupHealth 用这一拍心跳替换会话里的组健康；只留这条会话在服务的节点（名单表里有的）。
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
			out = append(out, NodeGroupMember{NodeID: n.NodeID, Group: g.Group, Member: g.Member, Up: g.Up})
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
