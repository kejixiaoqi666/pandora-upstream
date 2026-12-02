package app

import (
	"context"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
)

// reportAccess 给系统状态的「节点访问留证」一项取此刻成立的记录器健康问题：久未上报的、记不全的服务器名。
type reportAccess struct {
	a *accesssvc.Service
}

func (r reportAccess) AccessIssues(ctx context.Context) (stale, lossy []string, err error) {
	issues, err := r.a.CurrentIssues(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, it := range issues {
		if it.Stale {
			stale = append(stale, it.Server)
		} else {
			lossy = append(lossy, it.Server)
		}
	}
	return stale, lossy, nil
}
