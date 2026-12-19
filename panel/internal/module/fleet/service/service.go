// Package service 是 fleet 模块的业务层：节点 CA（生成、封存、签发与证书解析）、节点端在线升级、
// pdnd 安装包与安装脚本的分发。服务器、机器、接入身份、会话与心跳都在 node：
// fleet 不 import node，要的服务器事实、会话收发、实时推送与下载地址经 Servers 端口（ports.go）由 node 实现。
package service

import (
	"context"
	"sync"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/fleet/repo"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// txRunner 是 *tx.Manager 的事务入口。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// Service 是 fleet 模块对外的唯一入口。
type Service struct {
	repo  *repo.Repo
	tx    txRunner
	audit auditWriter
	now   func() time.Time

	// servers 是 node 实现的服务器、会话与地址端口（ports.go 的 UseServers）
	servers Servers

	// 节点端一键安装的分发（pdnd_dist.go 的 UsePdndDist）：二进制目录与写进安装脚本的面板地址
	pdnd        pdndDist
	publication sync.RWMutex // 撤回与建任务互斥；已打开的下载不持锁
	archive     sync.Mutex   // 同一清单只发布一份副本

	// 节点端收敛（rollout.go）：一拍用的可注入件与上一拍的摘要，零值即生产缺省
	rollout rolloutRuntime
}

// New 构造 fleet service。
func New(r *repo.Repo, txm *tx.Manager, audit *auditsvc.Service) *Service {
	return &Service{repo: r, tx: txm, audit: audit, now: time.Now}
}

// MissingPorts 返回还没注入的必需端口名（装配完成后由 internal/app 统一检查）。
// 不算必需：pdnd（UsePdndDist 是配置值，不是端口）。
func (s *Service) MissingPorts() []string {
	if s.servers == nil {
		return []string{"Servers"}
	}
	return nil
}
