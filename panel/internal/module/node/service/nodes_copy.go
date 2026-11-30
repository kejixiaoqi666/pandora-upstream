package service

// 复制节点：把一个已配置协议的节点复制成一份新的草稿。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	// nodeCopySuffix 是自动取名时接在原名后面的字样：「原名 副本」「原名 副本 2」……
	nodeCopySuffix = "副本"
	// nodeCopyNameTries 是自动取名最多试几次；名字全被占用时回 409，让管理员自己起名。
	nodeCopyNameTries = 50
	// nodeCopyPortTries 是复制时从源端口往上找空端口最多试几个。
	nodeCopyPortTries = 200
)

// CopyNode 复制一个节点：协议类型与协议配置（含密钥，原样从库里取，不经抹敏感值的响应形态）、池、展示名、国家、倍率与时段倍率、
// 标签、流量上限与重置日、排序都带上；源节点绑了服务器时留在同一台、地址照抄、端口自动挑空的（copyPort），否则不绑。
// 复制出来的是一份草稿（隐藏），不带中转、ECH 密钥与本周期用量。
// name 为空时自动取「原名 副本」，重名就加序号；给了名字就原样用，重名回 409。
func (s *Service) CopyNode(ctx context.Context, id uuid.UUID, name string) (AdminNode, error) {
	src, found, err := s.repo.NodeByID(ctx, id, false)
	if err != nil {
		return AdminNode{}, err
	}
	if !found {
		return AdminNode{}, errs.New(errs.NotFound)
	}
	if src.NodeType == nil || *src.NodeType == "" || src.ProtocolSchemaVersion <= 0 {
		return AdminNode{}, inventoryConflict("这个节点还没有配置协议，没有可复制的内容")
	}
	rate := src.TrafficRate
	in := NodeInput{
		PoolIDs:             nodePoolIDs(src.PoolIDs),
		NodeType:            *src.NodeType,
		TrafficRate:         &rate,
		DisplayName:         nodeStr(src.DisplayName),
		CountryCode:         nodeStr(src.CountryCode),
		ProtocolConfig:      json.RawMessage(src.ProtocolConfig),
		SortOrder:           src.SortOrder,
		Tags:                decodeNodeTags(src.Tags),
		TrafficLimitBytes:   src.TrafficLimitBytes,
		TrafficResetDay:     src.TrafficResetDay,
		SpeedLimitKbps:      src.SpeedLimitKbps,
		TrafficRateSchedule: decodeRateScheduleInputs(src.TrafficRateSchedule),
	}
	extra := map[string]any{"copied_from": src.ID.String(), "copied_from_name": src.Name}
	// 照 Xboard：复制留在原服务器上、端口自动挑一个空的，复制出来仍是草稿（隐藏）。挑不到空端口或服务器满了就不绑。
	if src.ServerID != nil {
		port, ok, err := s.copyPort(ctx, src)
		if err != nil {
			return AdminNode{}, err
		}
		if ok {
			sid := *src.ServerID
			in.ServerID, in.ServerPort, in.ServerHost = &sid, port, nodeStr(src.ServerHost)
		}
	}
	out, err := s.copyNamed(ctx, src.Name, name, in, extra)
	if in.ServerID != nil && copyBindingRefused(err) {
		in.ServerID, in.ServerPort, in.ServerHost = nil, 0, ""
		return s.copyNamed(ctx, src.Name, name, in, extra)
	}
	return out, err
}

// copyPort 从源节点端口往上找同一服务器上没被占、也不是保留端口的端口（最多试 nodeCopyPortTries 个）。
// 只是预选：真正的占用检查仍在 createNode 的服务器行锁内做，并发抢到同一个时由 copyBindingRefused 退回不绑。
func (s *Service) copyPort(ctx context.Context, src model.Node) (int, bool, error) {
	srv, found, err := s.repo.ServerByID(ctx, *src.ServerID, false)
	if err != nil || !found || srv.Status == ServerRetired {
		return 0, false, err
	}
	l4 := protocol.ListenL4(*src.NodeType, json.RawMessage(src.ProtocolConfig))
	panel := defaultNodePortPolicy.panelHost(portCheckAddrs(nodeStr(src.ServerHost), srv))
	start := nodeInt(src.ServerPort)
	if start <= 0 {
		start = 20000
	}
	for p := start + 1; p <= 65535 && p <= start+nodeCopyPortTries; p++ {
		if _, err := defaultNodePortPolicy.checkReserved(p, panel); err != nil {
			continue
		}
		_, taken, err := s.repo.NodePortHolder(ctx, srv.ID, p, protocol.ConflictingL4s(l4), nil)
		if err != nil {
			return 0, false, err
		}
		if !taken {
			return p, true, nil
		}
	}
	return 0, false, nil
}

// copyBindingRefused 判断复制时是不是因为服务器那边（容量满、端口刚被抢、能力不支持、跳跃端口）建不了：这时退回不绑服务器再建一次。
func copyBindingRefused(err error) bool {
	if err == nil {
		return false
	}
	e := errs.As(err)
	for _, k := range []string{"server_id", "server_port", "capacity_nodes", "node_type"} {
		if _, ok := e.Fields[k]; ok {
			return true
		}
	}
	return false
}

// copyNamed 按给定名字建；名字为空时依次试「原名 副本」「原名 副本 2」……
func (s *Service) copyNamed(ctx context.Context, base, name string, in NodeInput, extra map[string]any) (AdminNode, error) {
	if strings.TrimSpace(name) != "" {
		in.Name = name
		return s.createNode(ctx, in, extra)
	}
	for n := 1; n <= nodeCopyNameTries; n++ {
		in.Name = nodeCopyName(base, n)
		// 先查再建：省掉一次必败的写；两个人同时复制抢同一个名字时，输的那个由下面的重名判断接着往下试
		taken, err := s.repo.NodeNameTaken(ctx, in.Name)
		if err != nil {
			return AdminNode{}, err
		}
		if taken {
			continue
		}
		out, err := s.createNode(ctx, in, extra)
		if err == nil {
			return out, nil
		}
		if !nodeNameTaken(err) {
			return AdminNode{}, err
		}
	}
	return AdminNode{}, inventoryConflict("自动取的副本名都被占用了，请自己起一个名字")
}

// nodeCopyName 返回第 n 个候选名：1 是「原名 副本」，之后是「原名 副本 n」；总长超过名称上限时截短原名。
func nodeCopyName(base string, n int) string {
	suffix := " " + nodeCopySuffix
	if n > 1 {
		suffix = fmt.Sprintf(" %s %d", nodeCopySuffix, n)
	}
	if room := nodeNameMax - utf8.RuneCountInString(suffix); utf8.RuneCountInString(base) > room {
		base = string([]rune(base)[:room])
	}
	return base + suffix
}

// nodeNameTaken 判断是不是「节点名称已存在」的 409（nodeWriteErr 的 repo.ErrNodeNameTaken 分支）。
func nodeNameTaken(err error) bool {
	e := errs.As(err)
	if e.Code != errs.Conflict {
		return false
	}
	_, ok := e.Fields["name"]
	return ok
}
