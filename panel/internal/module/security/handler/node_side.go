package handler

import (
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
)

// 画像里的节点侧 DTO（IP 画像、账号画像共用）。没装配或没有记录时整块为 null。

type nodeSourceDTO struct {
	IP       string     `json:"ip"`
	Events   int64      `json:"events"`
	LastSeen *time.Time `json:"last_seen"`
	Blocked  bool       `json:"blocked"`
	Level    int        `json:"level"`
	Band     string     `json:"band"`
	Score    int        `json:"score"`
}

type nodeHolderDTO struct {
	UserID uuid.UUID `json:"user_id"`
	Email  string    `json:"email"`
	Nodes  int       `json:"nodes"`
	Days   int       `json:"days"`
	Hits   int       `json:"hits"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
}

type nodeIPDTO struct {
	Defense *nodeSourceDTO  `json:"defense"`
	Holders []nodeHolderDTO `json:"holders"`
}

type nodeUsageDayDTO struct {
	Day     string `json:"day"`
	Devices int    `json:"devices"`
	Nodes   int    `json:"nodes"`
	Bytes   int64  `json:"bytes"`
}

type nodeUsageNodeDTO struct {
	NodeID  uuid.UUID `json:"node_id"`
	Name    string    `json:"name"`
	Devices int       `json:"devices"`
	Days    int       `json:"days"`
	Last    time.Time `json:"last"`
	Bytes   int64     `json:"bytes"`
}

type nodeUsageDTO struct {
	Days    []nodeUsageDayDTO  `json:"days"`
	Nodes   []nodeUsageNodeDTO `json:"nodes"`
	Flagged []nodeSourceDTO    `json:"flagged"`
}

func nodeSourceToDTO(f service.NodeSourceFacts) nodeSourceDTO {
	return nodeSourceDTO(f)
}

func nodeIPToDTO(v *service.NodeIPView) *nodeIPDTO {
	if v == nil {
		return nil
	}
	out := &nodeIPDTO{Holders: make([]nodeHolderDTO, 0, len(v.Holders))}
	if v.Defense != nil {
		d := nodeSourceToDTO(*v.Defense)
		out.Defense = &d
	}
	for _, h := range v.Holders {
		out.Holders = append(out.Holders, nodeHolderDTO(h))
	}
	return out
}

func nodeUsageToDTO(u *service.NodeUsage) *nodeUsageDTO {
	if u == nil {
		return nil
	}
	out := &nodeUsageDTO{Days: make([]nodeUsageDayDTO, 0, len(u.Days)), Nodes: make([]nodeUsageNodeDTO, 0, len(u.Nodes)), Flagged: make([]nodeSourceDTO, 0, len(u.Flagged))}
	for _, d := range u.Days {
		out.Days = append(out.Days, nodeUsageDayDTO(d))
	}
	for _, n := range u.Nodes {
		out.Nodes = append(out.Nodes, nodeUsageNodeDTO(n))
	}
	for _, f := range u.Flagged {
		out.Flagged = append(out.Flagged, nodeSourceToDTO(f))
	}
	return out
}
